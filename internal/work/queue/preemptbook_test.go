package queue

import (
	"context"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
	"github.com/Avalanche-io/c4-operator/internal/work/class"
	"github.com/Avalanche-io/c4-operator/work/sched"
)

// The trade's preemptions per unit, as status carries them, can be
// recomputed by anyone from the job's decision transitions in the book
// alone: a request (a stop or a yield for one of the trade's three
// reasons) counts once, and a safepoint-continue takes back the unit's
// pending request when that request was the trade's. The history is
// generated: hard stops and requests to yield for every reason,
// withdrawals, stops at safe points and at yield deadlines, unrelated
// decisions, and leader restarts that read status back into a fresh
// memory. After every step the count recomputed from the book equals
// status's.
func TestThePreemptionCountIsRecomputedFromTheBook(t *testing.T) {
	d, err := class.Lookup("render")
	if err != nil {
		t.Fatal(err)
	}
	const units = 4
	plan := &class.Plan{}
	for i := 0; i < units; i++ {
		plan.Units = append(plan.Units, class.Unit{Index: i, Slots: 1})
	}
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	viewOf := func(m *jobMem) *view {
		running := map[int]runInfo{}
		for i := 0; i < units; i++ {
			running[i] = runInfo{pool: "cpu", slots: 1, started: clock}
		}
		return &view{job: &c4v1.WorkJob{}, key: "ns/job", mem: m, driver: d, running: running}
	}
	m := &jobMem{plan: plan}
	v := viewOf(m)
	q, ctx := &Queue{}, context.Background()
	var book []api.Transition
	var prev c4v1.WorkJobStatus
	write := func() {
		st := q.status(clock, sched.Decisions{}, v)
		book = append(book, transitions("ns/job", "p", &prev, &st, clock)...)
		prev = st
	}
	// What a reader of the book knows: the trade's three reasons.
	trade := map[string]bool{string(sched.ReasonReclaim): true, string(sched.ReasonFeasibility): true, string(sched.ReasonGuard): true}
	fromBook := func() map[string]int32 {
		count, pending := map[int]int32{}, map[int]bool{}
		for _, tr := range book {
			if tr.Kind != "decision" || tr.Unit == nil {
				continue
			}
			u, reason := *tr.Unit, strings.TrimPrefix(tr.Message, tr.Do+": ")
			switch tr.Do {
			case "stop":
				if trade[reason] {
					count[u]++
				}
				pending[u] = false
			case "yield":
				if trade[reason] {
					count[u]++
				}
				pending[u] = trade[reason]
			case "safepoint-continue":
				if pending[u] {
					count[u]--
				}
				pending[u] = false
			case "safepoint-stop":
				pending[u] = false
			}
		}
		out := map[string]int32{}
		for u, n := range count {
			if n > 0 {
				out[strconv.Itoa(u)] = n
			}
		}
		return out
	}

	reasons := []string{string(sched.ReasonReclaim), string(sched.ReasonFeasibility), string(sched.ReasonGuard),
		string(sched.ReasonHoldStop), string(sched.ReasonCapacity), string(sched.ReasonWrangler)}
	rng := rand.New(rand.NewPCG(1, 2))
	open := map[int]string{} // each unit's pending request to yield, as its pod carries it
	restarts, withdrawn := 0, 0
	for i := 0; i < 600; i++ {
		clock = clock.Add(time.Minute)
		u := rng.IntN(units)
		rec := func(kind, reason string) { q.recordDecision(ctx, v, u, kind, reason, "", clock) }
		switch rng.IntN(8) {
		case 0: // a hard stop
			rec("stop", reasons[rng.IntN(len(reasons))])
			delete(open, u)
		case 1, 2: // a request to yield
			if open[u] == "" {
				r := reasons[rng.IntN(len(reasons))]
				rec("yield", r)
				open[u] = r
			}
		case 3: // withdrawn at its safe point, as answerSafepoint does
			if r := open[u]; r != "" {
				m.takeBack(u, r)
				rec("safepoint-continue", "the stop is no longer pending")
				delete(open, u)
				withdrawn++
			}
		case 4: // stopped at its safe point
			if open[u] != "" {
				rec("safepoint-stop", "reclaiming the project's nominal quota")
				delete(open, u)
			}
		case 5: // stopped by the queue at its yield deadline
			if open[u] != "" {
				rec("stop", reasonYieldDeadline)
				delete(open, u)
			}
		case 6: // a decision that is not a preemption
			rec("placed", "on n0 (locality)")
		case 7: // a new leader: status read back into a fresh memory
			write()
			m = newMem()
			m.load(&c4v1.WorkJobSpec{}, &prev)
			m.plan = plan
			v = viewOf(m)
			restarts++
		}
		write()
		got, want := fromBook(), prev.UnitPreemptions
		if len(got) != len(want) {
			t.Fatalf("step %d: from the book %v, status %v", i, got, want)
		}
		sum := int32(0)
		for k, n := range want {
			sum += n
			if got[k] != n {
				t.Fatalf("step %d: unit %s: from the book %d, status %d (book %v, status %v)", i, k, got[k], n, got, want)
			}
		}
		if prev.Preemptions != sum {
			t.Fatalf("step %d: status.preemptions %d, the units' sum %d", i, prev.Preemptions, sum)
		}
	}
	if restarts < 20 || withdrawn < 20 || len(prev.UnitPreemptions) == 0 {
		t.Fatalf("the history did not reach the cases: %d restarts, %d withdrawals, final count %v", restarts, withdrawn, prev.UnitPreemptions)
	}
	t.Logf("%d steps, %d restarts, %d withdrawals, %d decision transitions; final count %v", 600, restarts, withdrawn, len(book), prev.UnitPreemptions)
}
