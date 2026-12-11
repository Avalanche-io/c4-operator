package queue

import (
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
// What counts is the trade's own preemptions (reclaim-nominal,
// restore-feasibility, guard-unit), read from the job's decision records:
// a person's hold-stop, a wrangler's suspend or a pool shrinking is not
// the trade choosing to take a unit, and never uses up its protection.
func TestThePolicyIsToldHowOftenAUnitWasPreempted(t *testing.T) {
	d, err := class.Lookup("render")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1765400000, 0)
	dec := func(unit int, kind string, r sched.PreemptReason) decisionRecord {
		return decisionRecord{Unit: unit, At: at, Kind: kind, Reason: string(r)}
	}
	m := &jobMem{plan: &class.Plan{Units: []class.Unit{{Index: 0, Slots: 1}, {Index: 1, Slots: 1}, {Index: 2, Slots: 1}}},
		decisions: []decisionRecord{
			// unit 0: taken twice by the trade, once softly
			dec(0, "stop", sched.ReasonReclaim), dec(0, "yield", sched.ReasonFeasibility),
			// unit 1: stopped twice by other things, and taken once
			dec(1, "stop", sched.ReasonHoldStop), dec(1, "stop", sched.ReasonCapacity), dec(1, "stop", sched.ReasonGuard),
			// unit 2: a wrangler's suspend only
			dec(2, "stop", sched.ReasonWrangler),
		}}
	run := runInfo{pool: "cpu", slots: 1, started: at}
	v := &view{job: &c4v1.WorkJob{}, key: "ns/job", mem: m, driver: d, running: map[int]runInfo{0: run, 1: run, 2: run}}
	got := map[string]int{}
	for _, ru := range schedJob(v, 0).RunningUnits {
		got[ru.ID] = ru.Preemptions
	}
	want := map[string]int{"ns/job#0": 2, "ns/job#1": 1, "ns/job#2": 0}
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
}

// After a leader restart the count comes back with the decisions the
// job's status kept: a unit the trade took twice is still at the cap.
func TestAUnitsPreemptionCountSurvivesARestart(t *testing.T) {
	d, err := class.Lookup("render")
	if err != nil {
		t.Fatal(err)
	}
	at := metav1.NewTime(time.Unix(1765400000, 0))
	st := &c4v1.WorkJobStatus{Decisions: []c4v1.WorkDecision{
		{Unit: 0, At: at, Kind: "stop", Reason: string(sched.ReasonReclaim)},
		{Unit: 0, At: at, Kind: "yield", Reason: string(sched.ReasonFeasibility)},
		{Unit: 0, At: at, Kind: "stop", Reason: string(sched.ReasonHoldStop)},
	}}
	m := newMem()
	m.load(&c4v1.WorkJobSpec{}, st)
	m.plan = &class.Plan{Units: []class.Unit{{Index: 0, Slots: 1}}}
	v := &view{job: &c4v1.WorkJob{}, key: "ns/job", mem: m, driver: d,
		running: map[int]runInfo{0: {pool: "cpu", slots: 1, started: at.Time}}}
	ru := schedJob(v, 0).RunningUnits
	if len(ru) != 1 || ru[0].Preemptions != 2 {
		t.Fatalf("after a restart the policy is told %+v, want 2 preemptions", ru)
	}
}
