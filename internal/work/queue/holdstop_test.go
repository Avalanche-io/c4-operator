package queue

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// Hold-stop gives back the stopped attempt once, however many ticks its
// pod takes to end. Before, every tick while the pod was still stopping
// gave one back again, so a unit that had already failed once came back
// with its retry refunded.
func TestHoldStopGivesBackOneAttempt(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 1)
	ctx := context.Background()
	node := ns + "-cpu-0"
	j := job(ns, "held", "render", "cpu-"+ns, map[string]string{"frames": "1", "estimateSeconds": "600"}, now.Add(4*time.Hour))
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	// One failure of its own: the retry is attempt 2.
	p := boundPod(t, ns, "held", node)
	*now = now.Add(time.Minute)
	finish(t, p, corev1.PodFailed, *now, 30*time.Second, nil)
	tick(t, q)
	tick(t, q)
	p = boundPod(t, ns, "held", node)
	if p.Annotations[c4v1.AnnotationAttempt] != "2" {
		t.Fatalf("the retry is attempt %s", p.Annotations[c4v1.AnnotationAttempt])
	}

	// Held across four ticks while its pod is still stopping (no kubelet
	// ends it in envtest, as a slow container wouldn't end at once).
	setHoldStop(t, j, true)
	for i := 0; i < 4; i++ {
		tick(t, q)
	}
	var cur corev1.Pod
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), &cur); err != nil || cur.DeletionTimestamp == nil {
		t.Fatalf("the hold-stop did not stop the pod: %v", err)
	}
	*now = now.Add(time.Minute)
	end(t, &cur, "", *now)
	setHoldStop(t, j, false)
	tick(t, q)
	tick(t, q)
	again := boundPod(t, ns, "held", node)
	if again.Annotations[c4v1.AnnotationAttempt] != "2" {
		t.Fatalf("after the hold-stop the unit runs as attempt %s, want 2: its failure's retry was given back", again.Annotations[c4v1.AnnotationAttempt])
	}
}

// Hold-stop stops a job's units though the policy doesn't see the job:
// here its pool stopped serving the job's owner after its unit started, so
// the job can't be scheduled and the policy's own hold-stop never meets it.
func TestHoldStopStopsAJobThePolicyDoesNotSee(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 1)
	ctx := context.Background()
	node := ns + "-cpu-0"
	j := job(ns, "unseen", "render", "cpu-"+ns, map[string]string{"frames": "1", "estimateSeconds": "600"}, now.Add(4*time.Hour))
	j.Annotations = map[string]string{c4v1.AnnotationOwner: "noor"}
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	p := boundPod(t, ns, "unseen", node)
	var pool c4v1.Pool
	if err := k8s.Get(ctx, client.ObjectKey{Name: "cpu-" + ns}, &pool); err != nil {
		t.Fatal(err)
	}
	pool.Spec.Owners = []string{"ivo"}
	if err := k8s.Update(ctx, &pool); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	setHoldStop(t, j, true)
	tick(t, q)
	var cur corev1.Pod
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), &cur); err != nil || cur.DeletionTimestamp == nil {
		t.Fatalf("a job on hold-stop that the policy can't see kept running: %v", err)
	}
}
