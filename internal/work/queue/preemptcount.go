package queue

import (
	"strconv"

	"github.com/Avalanche-io/c4-operator/work/sched"
)

// The trade's preemptions, per unit (DESIGN 10.13: "a unit is preempted at
// most twice"). The trade between jobs asks a unit to give way for one of
// three reasons, reclaim-nominal, restore-feasibility and guard-unit: a
// hard stop, or a request to yield at its next safe point. Each request
// counts once, when it is asked. A request withdrawn at the unit's safe
// point (safepoint-continue) is taken back. A request the unit outran, by
// finishing or failing on its own first, still counts: a finished unit's
// count bears on nothing, and a unit that failed carries one request into
// its retry, so MaxPreemptionsPerUnit can bind early by that one and never
// late. A person's hold-stop, a wrangler's suspend, a pool shrinking and
// the queue's own stop at a yield deadline are not the trade choosing to
// take a unit, and are not counted.
//
// The count lives in the job's memory, changes only as a decision is
// recorded, and is written to status per unit (unitPreemptions) and summed
// (preemptions). A new leader reads it back from status and adds what it
// records; the decisions status keeps (the newest 16) are never counted
// again. Every change is a decision the book carries (book.go: a decision
// transition per new decision), so the count can be recomputed from the
// job's transitions alone.

// reasonYieldDeadline is the reason of the stop the queue carries out when
// a unit asked to yield has not by its deadline (yieldGrace).
const reasonYieldDeadline = "yield-deadline"

// isTrade reports whether a decision's reason is one of the trade's own.
func isTrade(reason string) bool {
	switch sched.PreemptReason(reason) {
	case sched.ReasonReclaim, sched.ReasonFeasibility, sched.ReasonGuard:
		return true
	}
	return false
}

// countDecision counts a decision the queue records for unit idx: a stop
// or a yield for one of the trade's reasons.
func (m *jobMem) countDecision(idx int, kind, reason string) {
	if (kind != "stop" && kind != "yield") || !isTrade(reason) {
		return
	}
	if m.preempted == nil {
		m.preempted = map[int]int{}
	}
	m.preempted[idx]++
}

// takeBack takes back a request to yield the unit was asked with (asked,
// the reason on its pod) when it is withdrawn at the unit's safe point.
func (m *jobMem) takeBack(idx int, asked string) {
	if !isTrade(asked) || m.preempted[idx] <= 0 {
		return
	}
	m.preempted[idx]--
	if m.preempted[idx] == 0 {
		delete(m.preempted, idx)
	}
}

// tradePreemptions is how often the trade took each unit, net of
// withdrawals: the count MaxPreemptionsPerUnit caps (see above).
func tradePreemptions(m *jobMem) map[int]int {
	return m.preempted
}

// preemptStatus is the count as status carries it: per unit, units taken
// at least once, and the job's sum.
func preemptStatus(m *jobMem) (map[string]int32, int32) {
	if len(m.preempted) == 0 {
		return nil, 0
	}
	per, sum := map[string]int32{}, int32(0)
	for idx, n := range m.preempted {
		if n > 0 {
			per[strconv.Itoa(idx)] = int32(n)
			sum += int32(n)
		}
	}
	return per, sum
}

// loadPreemptions reads the count back from status. A status written
// before the count was kept per unit has no unitPreemptions; when it says
// the job was preempted, the count is read once from the decisions it
// kept, as the cap read it then.
func (m *jobMem) loadPreemptions(per map[string]int32, sum int32) {
	m.preempted = map[int]int{}
	for k, n := range per {
		if i, err := strconv.Atoi(k); err == nil && n > 0 {
			m.preempted[i] = int(n)
		}
	}
	if per != nil || sum == 0 {
		return
	}
	for _, d := range m.decisions {
		m.countDecision(d.Unit, d.Kind, d.Reason)
	}
}
