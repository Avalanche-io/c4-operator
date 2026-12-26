package queue

import (
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/work/class"
	"github.com/Avalanche-io/c4-operator/work/estimate"
	"github.com/Avalanche-io/c4-operator/work/sched"
)

// A unit the trade has taken twice is at MaxPreemptionsPerUnit and is not
// taken a third time (DESIGN 10.13: "a unit is preempted at most twice").
// The count is read from the job's decisions, and a new leader reads back
// only the decisions status keeps, the newest 16. Here unit 0 is taken
// twice, then the job records 16 more decisions (placements of another
// unit), and a new leader reads the status the queue wrote: what is it
// told about unit 0, and does the policy then take unit 0 again?
func TestTheCapStillCountsAfterANewLeaderReadsStatus(t *testing.T) {
	d, err := class.Lookup("render")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	plan := &class.Plan{Units: []class.Unit{{Index: 0, Slots: 1}, {Index: 1, Slots: 1}}}
	m := &jobMem{plan: plan}
	// Recorded as the queue records them.
	rv := &view{job: &c4v1.WorkJob{}, key: "ns/job", mem: m, driver: d}
	rq, ctx := &Queue{}, context.Background()
	rq.recordDecision(ctx, rv, 0, "stop", string(sched.ReasonReclaim), "ns/other", at)
	rq.recordDecision(ctx, rv, 0, "yield", string(sched.ReasonFeasibility), "ns/other", at.Add(time.Minute))
	for i := 0; i < 16; i++ {
		rq.recordDecision(ctx, rv, 1, "placed", "on n0 (locality)", "", at.Add(time.Duration(2+i)*time.Minute))
	}
	told := func(m *jobMem) int {
		v := &view{job: &c4v1.WorkJob{}, key: "ns/job", mem: m, driver: d,
			running: map[int]runInfo{0: {pool: "cpu", slots: 1, started: at.Add(time.Hour)}}}
		for _, ru := range schedJob(v, 0).RunningUnits {
			if ru.ID == "ns/job#0" {
				return ru.Preemptions
			}
		}
		t.Fatal("unit 0 is not running")
		return 0
	}
	before := told(m)
	if before != 2 {
		t.Fatalf("before a restart the policy is told %d preemptions for unit 0, want 2", before)
	}

	// A new leader: the status the queue wrote, read back into a fresh memory.
	st := (&Queue{}).status(at.Add(2*time.Hour), sched.Decisions{}, &view{key: "ns/job", job: &c4v1.WorkJob{}, mem: m})
	m2 := newMem()
	m2.load(&c4v1.WorkJobSpec{}, &st)
	m2.plan = plan
	after := told(m2)
	t.Logf("status keeps %d of the job's %d decisions; the new leader is told %d preemptions for unit 0 (%d before); status.preemptions %d",
		len(st.Decisions), len(m.decisions), after, before, st.Preemptions)

	// What the policy does with each count: unit 0 is the borrower's unit
	// with the least work to lose, so a reclaim takes it unless the cap
	// protects it.
	taken := func(preemptions int) bool {
		p := sched.Job{ID: "ns/job", Project: "p", Class: "render", Submitted: at, Ready: at,
			Pools: []string{"cpu"}, SlotsPerUnit: 1, Estimate: estimate.Summary{W: 3600, W90: 3600},
			Preemptible: true, LastRunning: at, Deadline: at.Add(72 * time.Hour), Running: map[string]int{"cpu": 10}}
		for i := 0; i < 10; i++ {
			ru := sched.RunningUnit{ID: fmt.Sprintf("ns/job#%d", 9-i), Pool: "cpu", Slots: 1,
				Started: at.Add(-10*time.Minute + time.Duration(i)*10*time.Second)}
			if i == 9 {
				ru.Preemptions = preemptions // ns/job#0: started last, least to lose
			}
			p.RunningUnits = append(p.RunningUnits, ru)
		}
		q := sched.Job{ID: "ns/q", Project: "q", Class: "render", Submitted: at, Ready: at,
			Pools: []string{"cpu"}, SlotsPerUnit: 1, Estimate: estimate.Summary{W: 40 * 3600, W90: 40 * 3600},
			Preemptible: true, LastRunning: at, Deadline: at.Add(10 * time.Hour), RunnableTotal: 50}
		for i := 0; i < 50; i++ {
			q.Runnable = append(q.Runnable, sched.UnitRef{ID: fmt.Sprintf("ns/q#%d", i)})
		}
		s := sched.Snapshot{Now: at, Pools: []sched.Pool{{Name: "cpu", Slots: 10, Used: 10}},
			Projects: []sched.Project{
				{Name: "p", Quotas: map[string]sched.Quota{"cpu": {Nominal: 6, BorrowingLimit: -1}}},
				{Name: "q", Quotas: map[string]sched.Quota{"cpu": {Nominal: 4, BorrowingLimit: -1}}},
			},
			Jobs: []sched.Job{p, q}}
		dec := sched.Decide(s, &sched.State{}, sched.DefaultConfig())
		if len(dec.Preempt) == 0 {
			t.Fatalf("the reclaim took nothing: the scenario does not reach the cap")
		}
		for _, pr := range dec.Preempt {
			if pr.Unit == "ns/job#0" {
				return true
			}
		}
		return false
	}
	if taken(before) {
		t.Fatalf("control: told %d preemptions, the policy takes unit 0 a third time", before)
	}
	if after != before {
		t.Errorf("after a new leader reads status, the policy is told %d preemptions for unit 0, not %d: the two stops are no longer among the %d decisions status keeps", after, before, len(st.Decisions))
	}
	if taken(after) {
		t.Errorf("after a new leader reads status, the policy takes unit 0 a third time: the cap binds late")
	}
}

// A unit asked to yield that does not by its deadline (yieldGrace) is
// deleted by the queue (queue.go, after the preemptions). Here three
// units of one job are asked to yield for a reclaim, as the queue asks:
// the pod's yield and yield-by annotations and a "yield" decision. Unit 0
// yields in time; units 1 and 2 are past their deadline, and a new leader
// deletes them, as it rebuilds what is pending (schedstate.go). Unit 1
// then ends as a killed process does (exit 143); unit 2 saves its work on
// SIGTERM and exits 0, as a trainer that checkpoints on a signal would.
// What in the job's records tells the forced stops from the stop in time?
func TestAForcedStopAtTheYieldDeadlineIsRecorded(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 3)
	ctx := context.Background()
	j := job(ns, "forced", "render", "cpu-"+ns, map[string]string{"frames": "1-3", "chunk": "1"}, now.Add(48*time.Hour))
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	var nodes corev1.NodeList
	if err := k8s.List(ctx, &nodes, client.MatchingLabels{"pool": ns + "-cpu"}); err != nil || len(nodes.Items) != 1 {
		t.Fatalf("nodes %v %v", err, nodes.Items)
	}
	pods := map[int]*corev1.Pod{}
	for u := 0; u < 3; u++ {
		p := podOfUnit(t, ns, "forced", u)
		bind(t, p, nodes.Items[0].Name)
		pods[u] = p
	}
	*now = now.Add(30 * time.Minute)
	asked := now.Add(-11 * time.Minute) // past yieldGrace (10 minutes)
	for u, p := range pods {
		by := asked.Add(yieldGrace)
		if u == 0 {
			by = now.Add(5 * time.Minute)
		}
		patch := client.MergeFrom(p.DeepCopy())
		p.Annotations[c4v1.AnnotationYield] = string(sched.ReasonReclaim)
		p.Annotations[c4v1.AnnotationYieldBy] = by.UTC().Format(time.RFC3339)
		if err := k8s.Patch(ctx, p, patch); err != nil {
			t.Fatal(err)
		}
	}
	got := get(t, ns, "forced")
	// As the leader that asked would have written them: each request, and
	// each unit's count.
	got.Status.UnitPreemptions = map[string]int32{}
	for u := 0; u < 3; u++ {
		got.Status.Decisions = append(got.Status.Decisions, c4v1.WorkDecision{Unit: int32(u), At: metav1.NewTime(asked.Truncate(time.Second)),
			Kind: "yield", Reason: string(sched.ReasonReclaim), For: ns + "/other"})
		got.Status.UnitPreemptions[fmt.Sprint(u)] = 1
	}
	got.Status.Preemptions = 3
	if err := k8s.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}

	// Unit 0 yields in time: it saved a checkpoint and exited 0.
	finish(t, pods[0], corev1.PodSucceeded, *now, 30*time.Minute, map[string]string{c4v1.AnnotationOutputTree: viewID("ckpt-0")})

	// A new leader stops units 1 and 2, past their deadline.
	q2 := newQueueFrom(q)
	tick(t, q2)
	for _, u := range []int{1, 2} {
		var p corev1.Pod
		if err := k8s.Get(ctx, client.ObjectKeyFromObject(pods[u]), &p); err != nil || p.DeletionTimestamp == nil {
			t.Fatalf("unit %d, past its yield deadline, was not deleted (%v)", u, err)
		}
		pods[u] = &p
	}
	*now = now.Add(30 * time.Second)
	end(t, pods[1], "", *now) // killed: exit 143
	finish(t, pods[2], corev1.PodSucceeded, *now, 31*time.Minute, map[string]string{c4v1.AnnotationOutputTree: viewID("ckpt-2")})
	tick(t, q2)
	tick(t, q2)

	got = get(t, ns, "forced")
	for _, x := range got.Status.Decisions {
		t.Logf("decision: unit %d %s %s for %s", x.Unit, x.Kind, x.Reason, x.For)
	}
	for _, y := range got.Status.Yields {
		t.Logf("yield: unit %d %s view %s", y.Unit, y.Reason, y.View)
	}
	for _, x := range got.Status.Interruptions {
		t.Logf("interruption: unit %d %s", x.Unit, x.Reason)
	}
	t.Logf("status.preemptions %d, interrupted %d", got.Status.Preemptions, got.Status.Interrupted)

	// The queue's stop at the deadline is a stop decision whose reason
	// names it, so the book tells the forced stops from the one in time. A
	// unit that saved on SIGTERM keeps its yield and view as well: both
	// are true.
	forced := map[int]bool{}
	for _, x := range got.Status.Decisions {
		if x.Kind == "stop" && x.Reason == reasonYieldDeadline {
			forced[int(x.Unit)] = true
		}
	}
	for _, u := range []int{1, 2} {
		if !forced[u] {
			t.Errorf("unit %d was deleted at its yield deadline and no decision records that the farm stopped it", u)
		}
	}
	if forced[0] {
		t.Errorf("unit 0 yielded in time and is recorded as stopped at its deadline")
	}
	yielded := map[int]bool{}
	for _, y := range got.Status.Yields {
		yielded[int(y.Unit)] = true
	}
	if !yielded[0] || !yielded[2] {
		t.Errorf("the units that saved their work (0 in time, 2 on SIGTERM) are not both recorded as yields: %v", yielded)
	}
	// The stop at the deadline carries out a request counted when asked:
	// each unit was taken once.
	for _, u := range []string{"0", "1", "2"} {
		if n := got.Status.UnitPreemptions[u]; n != 1 {
			t.Errorf("unit %s: %d preemptions, want 1 (its one request)", u, n)
		}
	}
}
