package queue

import (
	"context"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// stoppedModelUnit is a capturing job whose second unit does model work,
// that unit's pod bound to the farm's node, deleted as it ran, and ended
// by its kubelet: Failed, with no capture report yet.
func stoppedModelUnit(t *testing.T, name string) (string, *Queue, *time.Time, *corev1.Pod, func(string) string) {
	t.Helper()
	ns, q, now, st := graphFarm(t)
	ctx := context.Background()
	j := job(ns, name, "graph", "cpu-"+ns, nil, now.Add(8*time.Hour))
	j.Spec.Inputs = []c4v1.WorkInput{{Materialization: "out", MountPath: "/out"}}
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	doc := putDoc(t, st, `{"version": 1, "units": [{"name": "impl", "reasoning": {"does": "model"}}]}`)
	finish(t, podOfUnit(t, ns, name, 0), corev1.PodSucceeded, *now, time.Minute,
		map[string]string{c4v1.AnnotationOutputExpand: doc, c4v1.AnnotationOutputTree: viewID("plan")})
	tick(t, q)
	p := podOfUnit(t, ns, name, 1)
	bind(t, p, ns+"-cpu-0")
	if err := k8s.Delete(ctx, p); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	end(t, p, "", *now)
	return ns, q, now, p, func(doc string) string { return putDoc(t, st, doc) }
}

// Every pod that ran is recorded after its node's capture report, however
// it ended: the Succeeded path always waited for it, and a stopped unit
// now does too. A model unit deleted as it ran ends Failed a moment before
// its node's capture lands (a kind run measured about a second); its
// tokens come with that capture. Before, the queue recorded the Failed pod
// on first sight, with no usage document, and released it, so the tokens
// counted as nothing and the capture found no pod to land on.
func TestAStoppedUnitIsRecordedAfterItsCaptureReport(t *testing.T) {
	ns, q, _, p, put := stoppedModelUnit(t, "stopped")
	ctx := context.Background()
	tick(t, q) // the queue sees it Failed, before its node has reported
	var held corev1.Pod
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), &held); err != nil {
		t.Fatalf("the stopped pod was let go before its node reported its capture (spend %+v): %v", get(t, ns, "stopped").Status.Spend, err)
	}
	usage := put(`{"models": [{"model": "claude-opus-5-5", "inputTokens": 1000, "outputTokens": 100, "costUSD": 0.10}]}`)
	annotatePod(t, p, map[string]string{c4v1.AnnotationOutputTree: viewID("stopped"), c4v1.AnnotationOutputUsage: usage})
	tick(t, q)
	tick(t, q)
	got := get(t, ns, "stopped")
	if sp := got.Status.Spend; sp == nil || sp.ModelTokens != 1100 || sp.TokenCost != "0.1000" || sp.Incomplete != "" {
		t.Fatalf("the stopped unit's tokens: %+v", sp)
	}
	if got.Status.Interrupted != 1 || got.Status.Interruptions[0].Reason != "Deleted" {
		t.Fatalf("interruptions %d %+v", got.Status.Interrupted, got.Status.Interruptions)
	}
	// Released: the queue's finalizer is off (deleted gracefully, the pod
	// itself goes when its kubelet says so).
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), &held); err == nil && slices.Contains(held.Finalizers, c4v1.FinalizerUnit) {
		t.Fatalf("the recorded pod is still held: finalizers %v", held.Finalizers)
	}
}

// A pod none of whose containers ever started (refused by its kubelet at
// admission, or deleted before it started anything) published no volume,
// wrote nothing and spent nothing: no capture report is owed, and it is
// recorded in the pass that sees it, as before.
func TestAFailedPodThatNeverRanIsRecordedAtOnce(t *testing.T) {
	ns, q, now, _ := graphFarm(t)
	ctx := context.Background()
	j := job(ns, "refused", "render", "cpu-"+ns, map[string]string{"frames": "1", "estimateSeconds": "60"}, now.Add(time.Hour))
	j.Spec.Inputs = []c4v1.WorkInput{{Materialization: "out", MountPath: "/out"}}
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	p := boundPod(t, ns, "refused", ns+"-cpu-0")
	p.Status.Phase = corev1.PodFailed
	p.Status.Reason, p.Status.Message = "OutOfcpu", "Pod was rejected: Node didn't have enough resource: cpu"
	if err := k8s.Status().Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	if ran(p) {
		t.Fatal("a pod with no container status ran")
	}
	tick(t, q)
	tick(t, q)
	var held corev1.Pod
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), &held); !apierrors.IsNotFound(err) {
		t.Fatalf("a refused pod waits for a capture report it is not owed (finalizers %v): %v", held.Finalizers, err)
	}
}

// A stopped pod that ran waits for its report as long as its node is
// there; when the node goes with the output, the Succeeded path's way out
// lets it go, and it is recorded.
func TestAStoppedUnitWaitsForItsReportUntilItsNodeIsGone(t *testing.T) {
	ns, q, _, p, _ := stoppedModelUnit(t, "waits")
	ctx := context.Background()
	tick(t, q)
	tick(t, q)
	if got := get(t, ns, "waits"); got.Status.Interrupted != 0 {
		t.Fatalf("recorded before its node reported: %d %+v", got.Status.Interrupted, got.Status.Interruptions)
	}
	var held corev1.Pod
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), &held); err != nil {
		t.Fatalf("let go before its node reported: %v", err)
	}
	var n corev1.Node
	if err := k8s.Get(ctx, client.ObjectKey{Name: ns + "-cpu-0"}, &n); err != nil {
		t.Fatal(err)
	}
	if err := k8s.Delete(ctx, &n); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	tick(t, q)
	if got := get(t, ns, "waits"); got.Status.Interrupted != 1 {
		t.Fatalf("not recorded once its node was gone: %d %+v", got.Status.Interrupted, got.Status.Interruptions)
	}
}
