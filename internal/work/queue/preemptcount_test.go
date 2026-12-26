package queue

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/work/class"
	"github.com/Avalanche-io/c4-operator/work/sched"
)

// The policy's trade between jobs takes a unit at most
// MaxPreemptionsPerUnit times (DESIGN 10.13: "The scheduler preempts only
// to reclaim a project's nominal quota, or to restore feasibility ... and
// a unit is preempted at most twice"), counting from what the queue tells
// it. Before, the queue told it 0 for every running unit, so the cap was
// never reached: a unit could be taken without end.
//
// What counts is the trade's own requests (reclaim-nominal,
// restore-feasibility, guard-unit), each once as the queue records it, net
// of a request withdrawn at the unit's safe point: a person's hold-stop, a
// wrangler's suspend, a pool shrinking or the queue's stop at a yield
// deadline is not the trade choosing to take a unit, and never uses up its
// protection.
func TestThePolicyIsToldHowOftenAUnitWasPreempted(t *testing.T) {
	d, err := class.Lookup("render")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1765400000, 0)
	m := &jobMem{plan: &class.Plan{Units: []class.Unit{{Index: 0, Slots: 1}, {Index: 1, Slots: 1}, {Index: 2, Slots: 1}, {Index: 3, Slots: 1}}}}
	run := runInfo{pool: "cpu", slots: 1, started: at}
	v := &view{job: &c4v1.WorkJob{}, key: "ns/job", mem: m, driver: d, running: map[int]runInfo{0: run, 1: run, 2: run, 3: run}}
	q, ctx := &Queue{}, context.Background()
	rec := func(unit int, kind string, r string) { q.recordDecision(ctx, v, unit, kind, r, "", at) }
	// unit 0: taken twice by the trade, once softly
	rec(0, "stop", string(sched.ReasonReclaim))
	rec(0, "yield", string(sched.ReasonFeasibility))
	// unit 1: stopped by other things, taken once, and once more stopped
	// at the deadline of that request
	rec(1, "stop", string(sched.ReasonHoldStop))
	rec(1, "stop", string(sched.ReasonCapacity))
	rec(1, "yield", string(sched.ReasonGuard))
	rec(1, "stop", reasonYieldDeadline)
	// unit 2: a wrangler's suspend only
	rec(2, "stop", string(sched.ReasonWrangler))
	// unit 3: asked to yield, and the request withdrawn at its safe point
	rec(3, "yield", string(sched.ReasonReclaim))
	m.takeBack(3, string(sched.ReasonReclaim))
	rec(3, "safepoint-continue", "the stop is no longer pending")
	got := map[string]int{}
	for _, ru := range schedJob(v, 0).RunningUnits {
		got[ru.ID] = ru.Preemptions
	}
	want := map[string]int{"ns/job#0": 2, "ns/job#1": 1, "ns/job#2": 0, "ns/job#3": 0}
	for id, n := range want {
		if got[id] != n {
			t.Errorf("%s: the policy is told %d preemptions, want %d", id, got[id], n)
		}
	}
	max := sched.DefaultConfig().MaxPreemptionsPerUnit
	if got["ns/job#0"] < max {
		t.Errorf("a unit the trade took %d times is below the cap of %d as the policy sees it", 2, max)
	}
	if got["ns/job#1"] >= max {
		t.Errorf("a unit the trade took once is at the cap of %d as the policy sees it", max)
	}
	st := q.status(at, sched.Decisions{}, v)
	if st.Preemptions != 3 || st.UnitPreemptions["0"] != 2 || st.UnitPreemptions["1"] != 1 || len(st.UnitPreemptions) != 2 {
		t.Errorf("status says %d preemptions, per unit %v; want 3, {0: 2, 1: 1}", st.Preemptions, st.UnitPreemptions)
	}
}

// After a leader restart the count comes back from status: the per-unit
// count it carries, plus what the new leader records, never the decisions
// it kept counted again. A status written before the count was kept per
// unit is read once from its decisions, as the cap read it then.
func TestAUnitsPreemptionCountSurvivesARestart(t *testing.T) {
	d, err := class.Lookup("render")
	if err != nil {
		t.Fatal(err)
	}
	at := metav1.NewTime(time.Unix(1765400000, 0))
	trade := []c4v1.WorkDecision{
		{Unit: 0, At: at, Kind: "stop", Reason: string(sched.ReasonReclaim)},
		{Unit: 0, At: at, Kind: "yield", Reason: string(sched.ReasonFeasibility)},
		{Unit: 0, At: at, Kind: "stop", Reason: string(sched.ReasonHoldStop)},
	}
	for _, c := range []struct {
		name string
		st   c4v1.WorkJobStatus
		want int
	}{
		{"the per-unit count", c4v1.WorkJobStatus{Decisions: trade, Preemptions: 2, UnitPreemptions: map[string]int32{"0": 2}}, 2},
		{"the per-unit count with no decisions kept", c4v1.WorkJobStatus{Preemptions: 2, UnitPreemptions: map[string]int32{"0": 2}}, 2},
		{"a status from before the per-unit count", c4v1.WorkJobStatus{Decisions: trade, Preemptions: 3}, 2},
		{"a request withdrawn before the restart", c4v1.WorkJobStatus{Decisions: []c4v1.WorkDecision{
			{Unit: 0, At: at, Kind: "yield", Reason: string(sched.ReasonReclaim)},
			{Unit: 0, At: at, Kind: "safepoint-continue", Reason: "the stop is no longer pending"},
		}}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMem()
			m.load(&c4v1.WorkJobSpec{}, &c.st)
			m.plan = &class.Plan{Units: []class.Unit{{Index: 0, Slots: 1}}}
			v := &view{job: &c4v1.WorkJob{}, key: "ns/job", mem: m, driver: d,
				running: map[int]runInfo{0: {pool: "cpu", slots: 1, started: at.Time}}}
			ru := schedJob(v, 0).RunningUnits
			if len(ru) != 1 || ru[0].Preemptions != c.want {
				t.Fatalf("after a restart the policy is told %+v, want %d preemptions", ru, c.want)
			}
			// What the new leader records adds to it.
			(&Queue{}).recordDecision(context.Background(), v, 0, "yield", string(sched.ReasonGuard), "", at.Time)
			if ru := schedJob(v, 0).RunningUnits; ru[0].Preemptions != c.want+1 {
				t.Fatalf("after one more request the policy is told %d, want %d", ru[0].Preemptions, c.want+1)
			}
		})
	}
}
