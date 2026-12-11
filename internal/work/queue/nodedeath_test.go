package queue

import (
	"context"
	"strconv"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// diesWithNode plays a node that dies under a running unit's pod: the pod
// ran for ran, the node controller marks it (reason, if any) and deletes
// it, and no kubelet is left to end it. The queue's clock moves past the
// pod's grace and deletingSlack from the API server's deletion stamp.
func diesWithNode(t *testing.T, q *Queue, now *time.Time, p *corev1.Pod, reason string, ran time.Duration) {
	t.Helper()
	ctx := context.Background()
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
		t.Fatal(err)
	}
	// The deletion is stamped by the API server's clock, so the run is
	// measured against that clock too.
	p.Status.Phase = corev1.PodRunning
	p.Status.StartTime = &metav1.Time{Time: time.Now().Add(-ran)}
	if reason != "" {
		p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue,
			Reason: reason, LastTransitionTime: metav1.Now()})
	}
	if err := k8s.Status().Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	if err := k8s.Delete(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil || p.DeletionTimestamp == nil {
		t.Fatalf("the deleted pod: %v", err)
	}
	*now = p.DeletionTimestamp.Time.Add(30*time.Second + deletingSlack + time.Second)
	tick(t, q)
	tick(t, q)
}

// podGC plays PodGC removing a pod whose node is gone: envtest has no
// kubelet to finish the graceful delete.
func podGC(t *testing.T, q *Queue, p *corev1.Pod) {
	t.Helper()
	if err := k8s.Delete(context.Background(), p, client.GracePeriodSeconds(0)); err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	tick(t, q)
}

// A unit whose node dies under it was stopped by the farm: an
// interruption, with the pod's DisruptionTarget reason where it has one
// and NodeLost otherwise (interrupt.go: such an attempt "does not count
// against its retries"). Its attempt is given back, so node deaths spend
// none of its retries, it is recorded once though a restart sees the pod
// again, and what it ran is counted in the job's spend.
func TestANodeDeathIsAnInterruption(t *testing.T) {
	ns, q, now := farm(t, "cpu", 2, 1)
	ctx := context.Background()
	j := job(ns, "sh050", "render", "cpu-"+ns, map[string]string{"frames": "1", "estimateSeconds": "60"}, now.Add(time.Hour))
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	node := ns + "-cpu-0"
	tick(t, q)
	check := func(i int, want string) {
		t.Helper()
		s := get(t, ns, "sh050").Status
		if s.Interrupted != int32(i+1) || len(s.Interruptions) != i+1 || s.Interruptions[i].Reason != want || s.Interruptions[i].Node != node {
			t.Fatalf("death %d: %d %+v", i+1, s.Interrupted, s.Interruptions)
		}
		if s.Attempts != "" || s.Units.Retrying != 0 {
			t.Fatalf("death %d spent a retry: attempts %q, %+v", i+1, s.Attempts, s.Units)
		}
	}
	for i, reason := range []string{"DeletionByTaintManager", ""} {
		p := boundPod(t, ns, "sh050", node)
		diesWithNode(t, q, now, p, reason, 10*time.Minute)
		want := reason
		if want == "" {
			want = "NodeLost"
		}
		check(i, want)
		if i == 0 {
			// A restart while the dead pod is still listed records it once.
			q = &Queue{Client: q.Client, Policy: q.Policy, Cfg: q.Cfg, Log: q.Log, Now: q.Now}
			tick(t, q)
			tick(t, q)
			check(i, want)
		}
		podGC(t, q, p)
	}
	// The retry budget is intact: the next attempt's own failure is retried.
	tick(t, q)
	p := boundPod(t, ns, "sh050", node)
	if p.Annotations[c4v1.AnnotationAttempt] != "1" {
		t.Fatalf("after two node deaths the unit runs as attempt %s", p.Annotations[c4v1.AnnotationAttempt])
	}
	*now = now.Add(time.Minute)
	finish(t, p, corev1.PodFailed, *now, 30*time.Second, nil)
	tick(t, q)
	s := get(t, ns, "sh050").Status
	if s.Phase == "Failed" || len(s.UnitStates["failed"]) > 0 {
		t.Fatalf("its own first failure, after two node deaths, failed the job: phase %s, %v, attempts %q", s.Phase, s.UnitStates, s.Attempts)
	}
	// Spend counts both dead attempts' ten minutes, each up to when its
	// delete was asked for (the deletion stamp less its grace), and the
	// failure's 30 s.
	if s.Spend == nil {
		t.Fatal("no spend")
	}
	h, _ := strconv.ParseFloat(s.Spend.ProceduralSlotHours, 64)
	if want := (20*time.Minute + 30*time.Second).Hours(); h < want-0.005 || h > want+0.005 {
		t.Fatalf("spend counts %.4f slot hours, want about %.4f (two dead attempts of 10 min, a failure of 30 s)", h, want)
	}
}

// The case this fix does not cover: a let-go pod whose node comes back and
// ends it Succeeded is read as the unit's own success, while the attempt
// that replaced it may be running. Covering it needs a durable mark on
// the pod that it was already recorded as interrupted, which this fix
// leaves out (the minimal form, plan step B1).
func TestANodeThatComesBackAndSucceedsDecidesNothing(t *testing.T) {
	t.Skip("not covered by the minimal fix: a let-go pod that later Succeeds is read as the unit's success; it needs a durable mark on the pod, left out on purpose (B1)")
	ns, q, now := farm(t, "cpu", 2, 1)
	ctx := context.Background()
	j := job(ns, "sh060", "render", "cpu-"+ns, map[string]string{"frames": "1", "estimateSeconds": "60"}, now.Add(time.Hour))
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	node := ns + "-cpu-0"
	tick(t, q)
	p := boundPod(t, ns, "sh060", node)
	diesWithNode(t, q, now, p, "", 10*time.Minute)
	tick(t, q)
	// The node is back and ends the old pod with a success of its own.
	*now = now.Add(time.Minute)
	finish(t, p, corev1.PodSucceeded, *now, 11*time.Minute, nil)
	tick(t, q)
	tick(t, q)
	if s := get(t, ns, "sh060").Status; len(s.UnitStates["succeeded"]) > 0 {
		t.Fatalf("the old pod's late success decided its unit: %v", s.UnitStates)
	}
}

// A node that comes back and ends the let-go pod Failed (its kubelet ends a
// pod it was told to delete) records nothing more: the death was recorded
// once, and the attempt that replaced it keeps its count.
func TestANodeThatComesBackAndFailsRecordsNothingMore(t *testing.T) {
	ns, q, now := farm(t, "cpu", 2, 1)
	ctx := context.Background()
	j := job(ns, "sh070", "render", "cpu-"+ns, map[string]string{"frames": "1", "estimateSeconds": "60"}, now.Add(time.Hour))
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	node := ns + "-cpu-0"
	tick(t, q)
	p := boundPod(t, ns, "sh070", node)
	diesWithNode(t, q, now, p, "", 10*time.Minute)
	tick(t, q)
	*now = now.Add(time.Minute)
	end(t, p, "", *now)
	tick(t, q)
	tick(t, q)
	if s := get(t, ns, "sh070").Status; s.Interrupted != 1 || s.Attempts != "" || len(s.UnitStates["failed"]) > 0 {
		t.Fatalf("the returning node's end of the old pod was recorded again: interrupted %d %+v, attempts %q, %v", s.Interrupted, s.Interruptions, s.Attempts, s.UnitStates)
	}
}
