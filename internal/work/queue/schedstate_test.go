package queue

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/work/sched"
)

// A new leader rebuilds the policy's state from what the old one
// recorded, before its first decision (DESIGN 10.19). The old leader left
// a job with four running units:
//   - unit 0 asked to yield (restore-feasibility, for another job), its
//     deadline still ahead: a stop in flight, not asked again;
//   - unit 1 asked to yield (guard-unit), its deadline passed while no
//     leader ran: stopped at once;
//   - unit 2 started by the starvation guard;
//   - unit 3's earlier attempt stopped for the other job (reclaim).
//
// Before, a new leader started with an empty state: each limit those
// records keep (no take-back within the hour, the per-pool rate limit,
// the guard's defer and floor, a unit not asked twice) was forgotten.
func TestANewLeaderRebuildsThePolicysStateFromTheRecords(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 4)
	ctx := context.Background()
	j := job(ns, "victim", "render", "cpu-"+ns, map[string]string{"frames": "1-4", "chunk": "1"}, now.Add(48*time.Hour))
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	var nodes corev1.NodeList
	if err := k8s.List(ctx, &nodes, client.MatchingLabels{"pool": ns + "-cpu"}); err != nil || len(nodes.Items) != 1 {
		t.Fatalf("nodes %v %v", err, nodes.Items)
	}
	pods := map[int]*corev1.Pod{}
	for u := 0; u < 4; u++ {
		p := podOfUnit(t, ns, "victim", u)
		bind(t, p, nodes.Items[0].Name)
		pods[u] = p
	}
	other := ns + "/other"
	annotate := func(u int, ann map[string]string) {
		p := pods[u]
		patch := client.MergeFrom(p.DeepCopy())
		for k, v := range ann {
			p.Annotations[k] = v
		}
		if err := k8s.Patch(ctx, p, patch); err != nil {
			t.Fatal(err)
		}
	}
	*now = now.Add(30 * time.Minute)
	annotate(0, map[string]string{c4v1.AnnotationYield: string(sched.ReasonFeasibility),
		c4v1.AnnotationYieldBy: now.Add(-5 * time.Minute).Add(yieldGrace).UTC().Format(time.RFC3339)})
	annotate(1, map[string]string{c4v1.AnnotationYield: string(sched.ReasonGuard),
		c4v1.AnnotationYieldBy: now.Add(-12 * time.Minute).Add(yieldGrace).UTC().Format(time.RFC3339)})
	annotate(2, map[string]string{c4v1.AnnotationDispatchTier: string(sched.TierStarvation)})
	got := get(t, ns, "victim")
	at := func(ago time.Duration) metav1.Time { return metav1.NewTime(now.Add(-ago).Truncate(time.Second)) }
	got.Status.Decisions = append(got.Status.Decisions,
		c4v1.WorkDecision{Unit: 3, At: at(20 * time.Minute), Kind: "stop", Reason: string(sched.ReasonReclaim), For: other},
		c4v1.WorkDecision{Unit: 1, At: at(12 * time.Minute), Kind: "yield", Reason: string(sched.ReasonGuard), For: other},
		c4v1.WorkDecision{Unit: 0, At: at(5 * time.Minute), Kind: "yield", Reason: string(sched.ReasonFeasibility), For: other})
	if err := k8s.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	yieldBy0 := pods[0].Annotations[c4v1.AnnotationYieldBy]

	// A new leader: no memory, only the records.
	q2 := newQueueFrom(q)
	tick(t, q2)
	doc := q2.st.Doc()
	key := ns + "/victim"
	unit := func(i int) string { return fmt.Sprintf("%s#%d", key, i) }

	if !slices.ContainsFunc(doc.Pending, func(p sched.PendingDoc) bool { return p.Unit == unit(0) && p.For == other }) {
		t.Errorf("unit 0's stop in flight is not pending: %+v", doc.Pending)
	}
	if !slices.ContainsFunc(doc.Took, func(x sched.TookDoc) bool { return x.Victim == key && x.For == other }) {
		t.Errorf("no take-back guard between %s and %s: %+v", key, other, doc.Took)
	}
	if !slices.ContainsFunc(doc.GuardHit, func(x sched.NamedTimeDoc) bool { return x.Name == key }) {
		t.Errorf("the guard's defer for %s is lost: %+v", key, doc.GuardHit)
	}
	if !slices.ContainsFunc(doc.Guard, func(x sched.NamedTimeDoc) bool { return x.Name == unit(2) }) {
		t.Errorf("unit 2 is not known as a guard start: %+v", doc.Guard)
	}
	n := 0
	for _, l := range doc.PreemptLog {
		if l.Pool == "cpu-"+ns {
			n = len(l.Times)
		}
	}
	if n != 3 {
		t.Errorf("the pool's recent preemptions: %d, want 3 (%+v)", n, doc.PreemptLog)
	}
	// Unit 0 is not asked again; unit 1, past its deadline, is stopped.
	var p0, p1 corev1.Pod
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(pods[0]), &p0); err != nil || p0.Annotations[c4v1.AnnotationYieldBy] != yieldBy0 {
		t.Errorf("unit 0 was asked again: yield-by %q, was %q (%v)", p0.Annotations[c4v1.AnnotationYieldBy], yieldBy0, err)
	}
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(pods[1]), &p1); err == nil && p1.DeletionTimestamp == nil {
		t.Errorf("unit 1, past its yield deadline, still runs")
	}
}
