package sched

import (
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// Planner selects how required slots R and planned shares are computed.
type Planner string

const (
	// PlanFluid (default) plans each pool group together: earliest
	// deadline first over the group's capacity, see planFluid.
	PlanFluid Planner = "fluid-edf"
	// PlanPerJob is DESIGN.md section 9.9 as written: each job's R is
	// W90/T on its own, and shares are water-filled over R.
	PlanPerJob Planner = "per-job"
)

// plan computes, for every job with an objective, its required slots R
// (the deadline-need tier's target), its planned share of current
// capacity (owned pools plus burst already requested), whether it is at
// risk at that share, and how late. It also records the shortfall that a
// burst would have to cover.
func (a *alloc) plan() {
	groups, capacity := a.groups()
	for _, g := range groups {
		if a.cfg.Planner == PlanPerJob {
			a.planPerJob(g, capacity[g[0].root])
			continue
		}
		a.planFluid(g, capacity[g[0].root])
		a.planSubsets(g)
		a.notePlan(g, capacity[g[0].root])
	}
	a.planNoPool()
	a.startAfterUpstream()
	for _, jc := range a.jobs {
		jc.Rb = jc.R * clamp(jc.j.Boost, 1, 2)
	}
}

// planNoPool marks a deadline job none of whose pools is in the snapshot
// (a pool removed or renamed, or not created yet): no capacity can be
// planned for it, so it is at risk and late without bound, and its
// message says why. Without this it was left out of the plan and read as
// on track, even past its deadline.
func (a *alloc) planNoPool() {
	for _, jc := range a.jobs {
		if !jc.hasDeadline || jc.j.Hold || jc.j.HoldStop || jc.W90 <= 0 {
			continue
		}
		known := false
		for _, name := range jc.j.Pools {
			if a.pools[name] != nil {
				known = true
				break
			}
		}
		if known {
			continue
		}
		jc.noPool = true
		jc.planOK = false
		jc.atRisk = true
		jc.share = 0
		jc.finish50, jc.finish90 = math.Inf(1), math.Inf(1)
		jc.lateBy = secs(bigSeconds)
		jc.shown = nil
	}
}

type groupMember struct {
	*jobCtx
	root string
	cap  float64 // planned attainable slots
}

// groups partitions jobs with an objective by the pools they may use:
// pools linked by any job that may use both are planned together, their
// slots treated as interchangeable (an approximation when jobs overlap
// only partly). Capacity counts burst slots already requested.
func (a *alloc) groups() ([][]groupMember, map[string]float64) {
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if parent[x] == "" || parent[x] == x {
			parent[x] = x
			return x
		}
		r := find(parent[x])
		parent[x] = r
		return r
	}
	var planned []*jobCtx
	for _, jc := range a.jobs {
		if jc.j.Hold || jc.j.HoldStop || !(jc.hasDeadline || jc.hasRate) {
			continue
		}
		first := ""
		for _, name := range jc.j.Pools {
			if a.pools[name] == nil {
				continue
			}
			if first == "" {
				first = find(name)
				continue
			}
			parent[find(name)] = first
		}
		if first != "" {
			planned = append(planned, jc)
		}
	}
	capacity := map[string]float64{}
	for _, ps := range a.poolList {
		c := float64(ps.p.Slots)
		if ps.p.Burst != nil {
			c += float64(max(0, ps.p.Burst.Requested-ps.p.Burst.Provisioned))
		}
		capacity[find(ps.p.Name)] += c
	}
	byRoot := map[string][]groupMember{}
	var roots []string
	for _, jc := range planned {
		var root string
		for _, name := range jc.j.Pools {
			if a.pools[name] != nil {
				root = find(name)
				break
			}
		}
		if byRoot[root] == nil {
			roots = append(roots, root)
		}
		byRoot[root] = append(byRoot[root], groupMember{jobCtx: jc, root: root, cap: a.attainable(jc, true)})
	}
	// A group's capacity is also bounded by what the projects planned in
	// it may use: a project with a borrowing limit cannot hold more than
	// its nominal quota plus the limit of a quota pool, however large
	// the pool. Planning with slots no planned project may use reports
	// work on time that will be late.
	out := make([][]groupMember, 0, len(roots))
	for _, r := range roots {
		g := byRoot[r]
		usable := 0.0
		seen := map[*projState]bool{}
		for _, m := range g {
			pr := m.proj
			if seen[pr] {
				continue
			}
			seen[pr] = true
			for _, ps := range a.poolList {
				if find(ps.p.Name) != r {
					continue
				}
				usable += a.usable(pr, ps)
			}
		}
		capacity[r] = math.Min(capacity[r], usable)
		out = append(out, g)
	}
	return out, capacity
}

// usable is how many of a pool's planned slots (ready, plus burst slots
// already requested) a project may hold under its quota.
func (a *alloc) usable(pr *projState, ps *poolState) float64 {
	c := float64(ps.p.Slots)
	if ps.p.Burst != nil {
		c += float64(max(0, ps.p.Burst.Requested-ps.p.Burst.Provisioned))
	}
	if !a.quotas || !ps.hasQuota {
		return c
	}
	q := a.quota(pr.p.Name, ps.p.Name)
	if q.BorrowingLimit < 0 {
		return c
	}
	return math.Min(c, float64(q.Nominal+q.BorrowingLimit))
}

// effective is the time by which a job's work must be done for its last
// wave of units to finish by the deadline: T - t_path when TailAware.
func (a *alloc) effective(jc *jobCtx) float64 {
	if a.cfg.TailAware {
		return jc.T - jc.tpath
	}
	return jc.T
}

// planPerJob is DESIGN.md 9.9 as written. R = W90/T per job (T less
// t_path when TailAware). Jobs feasible on their own (S >= 0 with all
// attainable capacity) are water-filled up to R, infeasible ones then get
// what is left by smallest remaining work, and surplus is spread evenly.
func (a *alloc) planPerJob(g []groupMember, C float64) {
	for _, m := range g {
		m.groupC = C
		m.planOK = m.feasible
		if m.hasDeadline {
			m.R = m.W90 / math.Max(a.effective(m.jobCtx), a.cfg.MinRemaining.Seconds())
		}
	}
	var w, c []float64
	var fi []int
	for i, m := range g {
		if !m.feasible {
			continue
		}
		fi = append(fi, i)
		w = append(w, m.R)
		c = append(c, math.Min(m.R, m.cap))
	}
	for k, x := range waterfill(w, c, C) {
		g[fi[k]].share = x
		C -= x
	}
	var inf []int
	for i, m := range g {
		if !m.feasible {
			inf = append(inf, i)
		}
	}
	sort.SliceStable(inf, func(p, q int) bool { return g[inf[p]].W < g[inf[q]].W })
	for _, i := range inf {
		x := math.Min(g[i].cap, math.Max(0, C))
		g[i].share = x
		C -= x
	}
	spreadSurplus(g, C)
	for _, m := range g {
		switch {
		case m.hasDeadline && m.W90 > 0:
			finish := math.Max(div(m.W90, m.share), m.tpath)
			if finish > m.T {
				m.atRisk = true
				m.lateBy = secs(finish - m.T)
				m.horizon = m.T
				m.deficit = m.W90 - m.share*m.T
			}
			m.finish90 = math.Max(div(m.W90, m.share), m.tpath)
			m.finish50 = math.Max(div(m.W, m.share), m.tpath)
		case m.hasRate:
			m.atRisk = m.share < m.R
		}
	}
}

func spreadSurplus(g []groupMember, C float64) {
	if C <= 1e-9 {
		return
	}
	w := make([]float64, len(g))
	c := make([]float64, len(g))
	for i, m := range g {
		w[i] = 1
		c[i] = math.Max(0, m.cap-m.share)
	}
	for i, x := range waterfill(w, c, C) {
		g[i].share += x
	}
}

// planFluid plans a pool group as one earliest-deadline-first fluid
// schedule over its capacity C. This replaces DESIGN.md's per-job
// R = W90/T, which treats every job as if it had the farm's future to
// itself: a job due in three days then claims a steady share during a
// nightly crunch it could have waited out, and when the group as a whole
// is overloaded every job falls short by the same fraction, so all of
// them are late together, while no single job looks infeasible against
// the whole pool.
//
//  1. Throughput jobs take their rate first.
//  2. Each deadline job must have its work done by its effective time
//     t_i = T_i - t_path_i (TailAware), so that its last wave of units
//     still ends by the deadline. A job that cannot do that even with all
//     its attainable slots (W90_i/A_i > t_i) is late on its own.
//  3. The rest are taken in order of t_i, and Moore-Hodgson selects the
//     on-time set: add each job; whenever the cumulative W90 exceeds C*t_i,
//     drop the job with the largest W90 so far. On a single resource this
//     minimizes the number of late jobs, which is what the overload rule
//     of section 9.9 asks for.
//  4. The on-time set runs as a fluid EDF schedule at the least constant
//     rate that meets every t_i: rho = max_k(cumulative W90 to k / t_k).
//     A job's R is what that schedule gives it now: rho flows to jobs in
//     order of t_i, jobs with the same deadline sharing in proportion to
//     W90, each up to its attainable slots. Later jobs get R = 0 now; they
//     are on time because earlier ones finish first.
//  5. Late jobs get what is left of C, smallest W90 first. Surplus is then
//     spread evenly up to each job's attainable slots to form its share.
//
// A job's planned finish is its fluid EDF completion at full capacity,
// (cumulative W90 to it)/C, plus t_path when TailAware; a late job's
// lateness is measured the same way, as if it were inserted in order.
// These figures count the critical path twice (its work is in W90 and
// in t_path), and that margin is kept on purpose: the on-time set, the
// deadline tier's order, the burst deficit and its pricing all use it.
// It stays when W90 is calibrated too (DESIGN 10.12): the overrun tail a
// calibrated 90th percentile leaves still costs more than the margin, as
// measured in the stress grid. What a job reports (AtRisk,
// LateBy, ETA, message) uses Graham's bound instead (see shown), so a job
// the margin alone makes late reads as on track, and a burst for it says
// it is margin against estimate uncertainty.
func (a *alloc) planFluid(g []groupMember, C float64) {
	var dl []groupMember
	for _, m := range g {
		if m.hasRate {
			x := math.Min(m.R, m.cap)
			m.share = x
			m.planOK = m.cap >= m.R
			m.atRisk = !m.planOK
			C -= x
			continue
		}
		dl = append(dl, m)
	}
	C = math.Max(C, 0)
	for _, m := range g {
		m.groupC = C
	}
	minT := a.cfg.MinRemaining.Seconds()
	eff := func(m groupMember) float64 { return a.effective(m.jobCtx) }
	sort.SliceStable(dl, func(i, j int) bool {
		ti, tj := eff(dl[i]), eff(dl[j])
		if ti != tj {
			return ti < tj
		}
		if !dl[i].j.Submitted.Equal(dl[j].j.Submitted) {
			return dl[i].j.Submitted.Before(dl[j].j.Submitted)
		}
		return dl[i].j.ID < dl[j].j.ID
	})
	inSet := map[*jobCtx]bool{}
	var late []groupMember
	var set []groupMember
	cum := 0.0
	for _, m := range dl {
		t := eff(m)
		if m.W90 <= 0 {
			inSet[m.jobCtx] = true
			set = append(set, m)
			continue
		}
		if t <= 0 || m.W90 > m.cap*t {
			late = append(late, m)
			continue
		}
		set = append(set, m)
		inSet[m.jobCtx] = true
		cum += m.W90
		if cum <= C*t+1e-6 {
			continue
		}
		big := -1
		for i, x := range set {
			if big < 0 || x.W90 > set[big].W90 {
				big = i
			}
		}
		cum -= set[big].W90
		delete(inSet, set[big].jobCtx)
		late = append(late, set[big])
		set = append(set[:big], set[big+1:]...)
	}
	// Fluid rate and allocation for the on-time set.
	rho := 0.0
	cum = 0
	for _, m := range set {
		cum += m.W90
		rho = math.Max(rho, cum/math.Max(eff(m), minT))
	}
	rho = math.Min(rho, C)
	left := rho
	for i := 0; i < len(set); {
		k := i + 1
		for k < len(set) && set[k].deadline.Equal(set[i].deadline) {
			k++
		}
		band := set[i:k]
		w := make([]float64, len(band))
		c := make([]float64, len(band))
		for b, m := range band {
			w[b] = math.Max(m.W90, 1)
			c[b] = m.cap
		}
		for b, x := range waterfill(w, c, left) {
			band[b].R = x
			band[b].share = x
			left -= x
		}
		i = k
	}
	used := rho - left
	// Late jobs: smallest remaining work first, from what is left.
	rest := C - used
	sort.SliceStable(late, func(i, j int) bool { return late[i].W90 < late[j].W90 })
	for _, m := range late {
		x := math.Min(m.cap, math.Max(0, rest))
		m.R = x
		m.share = x
		rest -= x
	}
	spreadSurplus(dl, math.Max(0, rest))
	// Planned finish, risk and shortfall, with the margin; shown is the
	// same plan under Graham's bound.
	cum, cum50, gcum, gcum50 := 0.0, 0.0, 0.0, 0.0
	for _, m := range set {
		m.planOK = true
		cum += m.W90
		cum50 += m.W
		m.finish90 = a.fluidFinish(m.jobCtx, cum, C)
		m.finish50 = a.fluidFinish(m.jobCtx, cum50, C)
		gcum += a.preTail(m.jobCtx, m.W90)
		gcum50 += a.preTail(m.jobCtx, m.W)
		m.shown = &shownPlan{finish50: a.fluidFinish(m.jobCtx, gcum50, C), finish90: a.fluidFinish(m.jobCtx, gcum, C)}
		m.in50, m.in90, m.gin50, m.gin90 = m.finish50, m.finish90, m.shown.finish50, m.shown.finish90
	}
	planned, gplanned := 0.0, 0.0
	for _, x := range set {
		planned += x.W90
		gplanned += a.preTail(x.jobCtx, x.W90)
	}
	// The on-time work by deadline, under Graham's bound at p90 and p50,
	// for what a late job reports (stealFinish).
	var dls, gc90, gc50 []float64
	c90, c50 := 0.0, 0.0
	for _, x := range set {
		c90 += a.preTail(x.jobCtx, x.W90)
		c50 += a.preTail(x.jobCtx, x.W)
		dls, gc90, gc50 = append(dls, eff(x)), append(gc90, c90), append(gc50, c50)
	}
	ahead90, ahead50 := 0.0, 0.0
	for _, m := range late {
		m.planOK = false
		m.atRisk = true
		t := eff(m)
		before, gbefore, gbefore50 := 0.0, 0.0, 0.0
		for _, x := range set {
			if eff(x) <= t {
				before += x.W90
				gbefore += a.preTail(x.jobCtx, x.W90)
				gbefore50 += a.preTail(x.jobCtx, x.W)
			}
		}
		finish, late := a.lateFinish(m, m.W90, before, planned, C)
		m.finish50 = finish
		m.in50, m.in90 = finish, finish
		// A job the plan makes late finishes after its deadline, by at
		// least a second, so its ETA and its lateness agree.
		late = math.Max(late, m.T+1)
		m.finish90 = late
		m.lateBy = secs(math.Max(0, late-m.T))
		m.horizon = t
		m.deficit = math.Max(math.Max(before+m.W90-C*t, m.W90-m.cap*t), m.W90-m.share*t)
		// Its lateness is priced at the share left to it now for as long as
		// its work takes (lateFinish's floor), so a burst can be bought for
		// it. What it reports is what the plan produces: what the on-time
		// work leaves it while that work stays on time, after the late
		// work served before it (stealFinish), and no earlier than
		// deadline order, under Graham's bound, if that is sooner than at
		// the share it has now for all its work. A trickle left now lasts
		// only while on-time work due soon needs the rest: a seven-minute
		// comp left 0.14 slots read 41 h. A burst for it is priced at the
		// floor, and says so (BurstSuggestion.Floor).
		w := a.preTail(m.jobCtx, m.W90)
		gfinish, glate := a.lateFinish(m, w, gbefore, gplanned, C)
		w50 := a.preTail(m.jobCtx, m.W)
		gfinish50, glate50 := a.lateFinish(m, w50, gbefore50, gplanned, C)
		m.gin50, m.gin90 = gfinish50, gfinish
		// The earlier of the two ways the plan finishes it (its share held
		// for all its work, or what the on-time work leaves it), and no
		// earlier than deadline order.
		g90 := math.Max(gfinish, math.Min(glate, a.stealFinish(m, w+ahead90, dls, gc90, C)))
		g50 := math.Min(g90, math.Max(gfinish50, math.Min(glate50, a.stealFinish(m, w50+ahead50, dls, gc50, C))))
		ahead90, ahead50 = ahead90+w, ahead50+w50
		s := &shownPlan{finish50: g50, finish90: g90}
		if g90 > m.T {
			s.atRisk = true
			s.lateBy = secs(math.Min(g90, bigSeconds) - m.T)
		}
		m.shown = s
	}
}

// stealFinish is when the plan finishes w of a late job's work in what
// the on-time work leaves it: by time t the group has done C*t of work, of
// which the on-time work due by t (cum, by deadline dls, both in deadline
// order) must be part, at t and at every later deadline, so the on-time
// jobs stay on time; the late job runs on at most its attainable slots.
// The fluid plan paces on-time work to its deadlines and gives late jobs
// what is left, so this is its finish as it is recomputed: a trickle left
// now lasts only while on-time work due soon needs the rest.
func (a *alloc) stealFinish(m groupMember, w float64, dls, cum []float64, C float64) float64 {
	if w <= 0 {
		return a.fluidFinish(m.jobCtx, 0, C)
	}
	// slack[k] is the least spare work C*d - cum over deadlines k and on.
	slack := make([]float64, len(dls)+1)
	slack[len(dls)] = math.Inf(1)
	for k := len(dls) - 1; k >= 0; k-- {
		slack[k] = math.Min(slack[k+1], C*dls[k]-cum[k])
	}
	t := math.Inf(1)
	for k := 0; k <= len(dls); k++ {
		start, before := 0.0, 0.0
		if k > 0 {
			start, before = math.Max(0, dls[k-1]), cum[k-1]
		}
		if slack[k] < w {
			continue
		}
		x := math.Max(start, div(w+before, C))
		if k == len(dls) || x < dls[k] {
			t = x
			break
		}
	}
	t = math.Max(t, div(w, math.Min(m.cap, C)))
	if a.cfg.TailAware {
		return t + m.tpath
	}
	return math.Max(t, m.tpath)
}

// lateFinish is a late job's finish with all its attainable slots
// (inserted in deadline order after before) and its finish in the plan,
// for w, the work it must do before its tail. The first carries the same
// tail as the test that made it late on its own (W90/A > T - t_path
// under TailAware), so a job late on its own is late in its finish too,
// never on time with LateBy 0. A member evicted to make the on-time set
// fit (the largest one, not always the latest) can finish by its
// deadline when inserted alone in deadline order, yet the plan runs it
// only at its share: it is late by at least what that share leaves, and
// that shortfall is what a burst must cover. With no share it runs after
// the whole on-time set (planned). Without this floor its lateness was
// priced at $0 and no burst for it could ever be requested without
// approval.
func (a *alloc) lateFinish(m groupMember, w, before, planned, C float64) (finish, late float64) {
	finish = math.Max(a.fluidFinish(m.jobCtx, before+w, C), a.fluidFinish(m.jobCtx, w, m.cap))
	late = finish
	if m.share > 0 {
		late = math.Max(late, a.fluidFinish(m.jobCtx, w, m.share))
	} else {
		late = math.Max(late, a.fluidFinish(m.jobCtx, planned+w, C))
	}
	return finish, late
}

// preTail is the part of work w a job must finish before its critical
// path's last stretch: w less the critical path's own work (t_path times
// the slots of the units on it) under TailAware, else w. List scheduling
// on A slots finishes within (W - k*t_path)/A + t_path (Graham's bound);
// using W there counts the critical path twice, so a single two-hour unit
// due in three hours on a free slot is planned to finish in four. Only
// what a job reports uses it (see planFluid).
func (a *alloc) preTail(jc *jobCtx, w float64) float64 {
	if !a.cfg.TailAware {
		return w
	}
	return math.Max(0, w-float64(jc.slots)*jc.tpath)
}

func (a *alloc) fluidFinish(jc *jobCtx, cum, C float64) float64 {
	f := div(cum, C)
	if a.cfg.TailAware {
		return f + jc.tpath
	}
	return math.Max(f, jc.tpath)
}

const maxSubsets = 64

// planState is the part of a job's context a plan writes.
type planState struct {
	R, share, groupC                     float64
	planOK, atRisk                       bool
	lateBy                               time.Duration
	finish50, finish90, horizon, deficit float64
	in50, in90, gin50, gin90             float64
	shown                                *shownPlan
}

func (jc *jobCtx) planState() planState {
	return planState{R: jc.R, share: jc.share, groupC: jc.groupC, planOK: jc.planOK, atRisk: jc.atRisk, lateBy: jc.lateBy,
		finish50: jc.finish50, finish90: jc.finish90, horizon: jc.horizon, deficit: jc.deficit, shown: jc.shown,
		in50: jc.in50, in90: jc.in90, gin50: jc.gin50, gin90: jc.gin90}
}

func (jc *jobCtx) setPlanState(p planState) {
	jc.R, jc.share, jc.groupC, jc.planOK, jc.atRisk, jc.lateBy = p.R, p.share, p.groupC, p.planOK, p.atRisk, p.lateBy
	jc.finish50, jc.finish90, jc.horizon, jc.deficit, jc.shown = p.finish50, p.finish90, p.horizon, p.deficit, p.shown
	jc.in50, jc.in90, jc.gin50, jc.gin90 = p.in50, p.in90, p.gin50, p.gin90
}

// planSubsets plans, inside a pool group, every set of pools some job may
// use (its pools in the snapshot) that is smaller than the whole group,
// with the jobs confined to it and its own capacity. Pools are grouped
// because some job may use both, and the group plan treats their slots as
// interchangeable; a job that may use only some of them can be late in
// what it may use while the group as a whole looks fine. On the global
// tutorial farm, Vancouver and Sydney lights that may also use London's
// CPUs linked three sites into one group of 7,000 slots, and London's
// dailies, 40,600 slot-hours due by 08:00 on London's 2,900 slots, were
// planned on time, so nothing burst until too late.
//
// A job takes the more pessimistic of the plans: at risk if late in
// either (with that plan's lateness and burst shortfall, which is what
// its own pools must cover), the larger R, the smaller share and
// capacity. Subsets are deduplicated, so the cost is one plan per
// distinct set of pools jobs use.
func (a *alloc) planSubsets(g []groupMember) {
	poolsOf := func(jc *jobCtx) []string {
		var out []string
		for _, name := range jc.j.Pools {
			if a.pools[name] != nil {
				out = append(out, name)
			}
		}
		sort.Strings(out)
		return slices.Compact(out)
	}
	all := map[string]bool{}
	sigs := map[string][]string{}
	for _, m := range g {
		ps := poolsOf(m.jobCtx)
		for _, p := range ps {
			all[p] = true
		}
		sigs[strings.Join(ps, ",")] = ps
	}
	keys := make([]string, 0, len(sigs))
	for k, ps := range sigs {
		if len(ps) < len(all) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	// Bounded cost: beyond maxSubsets distinct sets, plan the ones with
	// the least capacity, where a shortfall the group hides is likeliest.
	// Sets come from the pools jobs name (pipelines and classes), not
	// from the number of jobs, so farms stay well under the bound.
	if len(keys) > maxSubsets {
		capOf := func(k string) float64 {
			c := 0.0
			for _, p := range sigs[k] {
				c += float64(a.pools[p].p.Slots)
			}
			return c
		}
		sort.SliceStable(keys, func(i, j int) bool { return capOf(keys[i]) < capOf(keys[j]) })
		keys = keys[:maxSubsets]
	}
	for _, k := range keys {
		in := map[string]bool{}
		for _, p := range sigs[k] {
			in[p] = true
		}
		var sub []groupMember
		projects := map[*projState]bool{}
		held := 0.0
		for _, m := range g {
			inside := true
			for _, p := range poolsOf(m.jobCtx) {
				inside = inside && in[p]
			}
			if inside {
				sub = append(sub, m)
				projects[m.proj] = true
				continue
			}
			// Slots that planned jobs outside the subset hold in its pools
			// are not the subset's: a job with other pools (a light that may
			// spill, or that staged its inputs here) keeps them while it runs.
			for name, n := range m.j.Running {
				if in[name] {
					held += float64(n)
				}
			}
		}
		C, usable := 0.0, 0.0
		for _, ps := range a.poolList {
			if !in[ps.p.Name] {
				continue
			}
			c := float64(ps.p.Slots)
			if ps.p.Burst != nil {
				c += float64(max(0, ps.p.Burst.Requested-ps.p.Burst.Provisioned))
			}
			C += c
			for pr := range projects {
				usable += a.usable(pr, ps)
			}
		}
		C = math.Max(0, math.Min(C, usable)-held)
		saved := make([]planState, len(sub))
		for i, m := range sub {
			saved[i] = m.planState()
		}
		a.planFluid(sub, C)
		for i, m := range sub {
			r := m.planState()
			cur := saved[i]
			if r.atRisk && (!cur.atRisk || r.lateBy > cur.lateBy) {
				cur.atRisk, cur.planOK, cur.lateBy = true, false, r.lateBy
				cur.finish50, cur.finish90, cur.horizon, cur.deficit = r.finish50, r.finish90, r.horizon, r.deficit
			}
			if r.shown != nil && r.shown.atRisk && (cur.shown == nil || !cur.shown.atRisk || r.shown.lateBy > cur.shown.lateBy) {
				cur.shown = r.shown
			}
			cur.in50, cur.in90 = math.Max(cur.in50, r.in50), math.Max(cur.in90, r.in90)
			cur.gin50, cur.gin90 = math.Max(cur.gin50, r.gin50), math.Max(cur.gin90, r.gin90)
			cur.R = math.Max(cur.R, r.R)
			cur.share = math.Min(cur.share, r.share)
			cur.groupC = math.Min(cur.groupC, r.groupC)
			m.setPlanState(cur)
		}
	}
}

// startAfterUpstream delays the planned finish of a deadline job still
// waiting on upstream jobs (Job.After) or for its NotBefore: it starts no
// earlier than their latest planned finish, or than NotBefore, and then
// takes its own duration, so its finish
// is the later of that and its place in the plan, and it is at risk if
// that passes its deadline. The plan above treats it as able to start
// now. Upstream finishes may themselves move, so this runs in rounds
// from each job's own plan until nothing moves. It changes what the job
// reports, not the shares or bursts: a job waiting on upstream work can
// use no slot now, and what makes it late is its upstream jobs, which
// carry its deadline (propagate) and burst for it.
func (a *alloc) startAfterUpstream() {
	type entry struct {
		jc   *jobCtx
		base planState
		gs   shownPlan
	}
	var es []entry
	for _, jc := range a.jobs {
		later := jc.j.NotBefore.After(a.now)
		if !jc.hasDeadline || len(jc.j.After) == 0 && !later || !jc.waiting() || jc.noPool || jc.j.Hold || jc.j.HoldStop {
			continue
		}
		es = append(es, entry{jc: jc, base: jc.planState(), gs: jc.view()})
	}
	for round := 0; round <= len(es); round++ {
		moved := false
		for _, e := range es {
			jc := e.jc
			s50, s90, g50, g90 := 0.0, 0.0, 0.0, 0.0
			if nb := jc.j.NotBefore; nb.After(a.now) {
				s := nb.Sub(a.now).Seconds()
				s50, s90, g50, g90 = s, s, s, s
			}
			for _, id := range jc.j.After {
				u := a.byID[id]
				if u == nil || u == jc || u.finish90 <= 0 {
					continue
				}
				v := u.view()
				s50, s90 = math.Max(s50, u.finish50), math.Max(s90, u.finish90)
				g50, g90 = math.Max(g50, v.finish50), math.Max(g90, v.finish90)
			}
			if s90 == jc.startAfter {
				continue
			}
			moved = true
			jc.startAfter, jc.startShown = s90, g90
			jc.setPlanState(e.base)
			// It cannot run before its upstream jobs finish: its finish is
			// that start and its own duration, and no earlier than its place
			// in deadline order behind the on-time work. Not the share the
			// plan leaves it now, as though it could run now: a seven-minute
			// comp given a trickle of a busy group read 39 h late behind a
			// light finishing in an hour. Its share and bursts are the plan's.
			d50, d90 := math.Max(div(jc.W, jc.A), jc.tpath), jc.duration()
			f50, f90 := math.Max(e.base.in50, s50+d50), math.Max(e.base.in90, s90+d90)
			jc.finish50, jc.finish90 = f50, f90
			jc.atRisk, jc.lateBy = f90 > jc.T, 0
			if jc.atRisk {
				jc.lateBy = secs(math.Min(f90, bigSeconds) - jc.T)
			}
			gs := shownPlan{finish50: math.Max(e.base.gin50, g50+d50), finish90: math.Max(e.base.gin90, g90+d90)}
			if gs.finish90 > jc.T {
				gs.atRisk = true
				gs.lateBy = secs(math.Min(gs.finish90, bigSeconds) - jc.T)
			}
			jc.shown = &gs
		}
		if !moved {
			return
		}
	}
}
