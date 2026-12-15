package queue

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// resumeMounts says what a unit's released attempt mounts for its resume.
func resumeMounts(t *testing.T, ns, name string) (attempt, resumeView string, mountsResume, released bool) {
	t.Helper()
	for _, p := range unitPods(t, ns, name) {
		if p.Status.Phase != "" && p.Status.Phase != corev1.PodPending {
			continue
		}
		for _, v := range p.Spec.Volumes {
			if v.CSI != nil && v.CSI.VolumeAttributes[c4v1.VolumeAttrMaterialization] == name+"-resume-u0" {
				mountsResume = true
			}
		}
		return p.Annotations[c4v1.AnnotationAttempt], envOf(p.Spec.Containers[0], "C4_RESUME_VIEW"), mountsResume, true
	}
	return "", "", false, false
}

// yieldThenResume runs an ml unit to a yield at v1 and releases its
// resumed attempt.
func yieldThenResume(t *testing.T, name string, retries int32) (string, *Queue, *time.Time) {
	t.Helper()
	ns, q, now := farm(t, "gpu", 1, 2)
	ctx := context.Background()
	j := job(ns, name, "ml", "gpu-"+ns, map[string]string{"ranks": "2", "steps": "100"}, now.Add(24*time.Hour))
	j.Spec.Inputs = []c4v1.WorkInput{{Materialization: "data", MountPath: "/data"}}
	j.Spec.Retries = &retries
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	endRunning(t, q, now, ns, name, corev1.PodSucceeded, map[string]string{c4v1.AnnotationYield: "reclaim-nominal", c4v1.AnnotationOutputTree: resumeV1})
	var m c4v1.Materialization
	if err := k8s.Get(ctx, types.NamespacedName{Namespace: ns, Name: name + "-resume-u0"}, &m); err != nil {
		t.Fatal(err)
	}
	m.Status.Phase, m.Status.ObservedGeneration, m.Status.ViewID = c4v1.PhaseReady, m.Generation, resumeV1
	if err := k8s.Status().Update(ctx, &m); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	if _, rv, mounts, ok := resumeMounts(t, ns, name); !ok || !mounts || rv != resumeV1 {
		t.Fatalf("the resumed attempt does not mount the resume view: %v %q %v", ok, rv, mounts)
	}
	return ns, q, now
}

const resumeV1 = "c45ZQpdqHMDeGu6tLjk8jmz9XJ2E8Bw7D5Kyxv4Kx3j8bWDE5WgtQ6vqvPXR4ofJXWhSWMLWHmNHx1QgGWy2Bgp6aR"

// A resume view is a stop's promise to the attempt after it: once that
// attempt succeeds it is spent. Status no longer names it, and a requeue
// of the finished unit runs it from the job's view.
func TestAResumeViewIsSpentWhenTheUnitSucceeds(t *testing.T) {
	ns, q, now := yieldThenResume(t, "spent", 2)
	j := endRunning(t, q, now, ns, "spent", corev1.PodSucceeded, map[string]string{c4v1.AnnotationOutputTree: resumeV1})
	if j.Status.Phase != "Succeeded" || len(j.Status.Resume) != 0 {
		t.Fatalf("after success: phase %s, resume %v", j.Status.Phase, j.Status.Resume)
	}
	annotate(t, j, c4v1.AnnotationRequeue, "r1:0")
	tick(t, q)
	tick(t, q)
	if attempt, rv, mounts, ok := resumeMounts(t, ns, "spent"); !ok || mounts || rv != "" {
		t.Fatalf("a requeued finished unit: released %v, attempt %s, mounts the resume view %v, C4_RESUME_VIEW %q", ok, attempt, mounts, rv)
	}
}

// A unit that has not succeeded keeps its resume view: its automatic
// retry and a requeue after it failed both continue from the last safe
// point.
func TestAFailedUnitKeepsItsResumeView(t *testing.T) {
	ns, q, now := yieldThenResume(t, "kept", 1)
	endRunning(t, q, now, ns, "kept", corev1.PodFailed, map[string]string{c4v1.AnnotationOutputTree: resumeV1})
	*now = now.Add(time.Hour)
	tick(t, q)
	if _, rv, mounts, ok := resumeMounts(t, ns, "kept"); !ok || !mounts || rv != resumeV1 {
		t.Fatalf("the automatic retry: released %v, mounts %v, C4_RESUME_VIEW %q", ok, mounts, rv)
	}
	j := endRunning(t, q, now, ns, "kept", corev1.PodFailed, map[string]string{c4v1.AnnotationOutputTree: resumeV1})
	*now = now.Add(time.Hour)
	tick(t, q)
	if j = get(t, ns, "kept"); j.Status.Phase != "Failed" {
		t.Fatalf("after its retries: %s", j.Status.Phase)
	}
	annotate(t, j, c4v1.AnnotationRequeue, "r1:0")
	tick(t, q)
	tick(t, q)
	if _, rv, mounts, ok := resumeMounts(t, ns, "kept"); !ok || !mounts || rv != resumeV1 {
		t.Fatalf("a requeue of the failed unit: released %v, mounts %v, C4_RESUME_VIEW %q", ok, mounts, rv)
	}
}

// endRunning ends a job's released unit with ann and ticks twice.
func endRunning(t *testing.T, q *Queue, now *time.Time, ns, name string, phase corev1.PodPhase, ann map[string]string) *c4v1.WorkJob {
	t.Helper()
	var p *corev1.Pod
	for _, x := range unitPods(t, ns, name) {
		if x.Status.Phase == "" || x.Status.Phase == corev1.PodPending {
			p = &x
		}
	}
	if p == nil {
		t.Fatalf("%s: no running unit: %v", name, get(t, ns, name).Status.UnitStates)
	}
	*now = now.Add(time.Minute)
	finish(t, p, phase, *now, 50*time.Second, ann)
	tick(t, q)
	tick(t, q)
	return get(t, ns, name)
}

// A job stored before a succeeded unit's view was spent at success (its
// status still names the view) is read back by a fresh queue with the view
// spent: a requeue of the finished unit runs from the job's view.
func TestAStoredSucceededUnitsResumeViewIsSpentAtLoad(t *testing.T) {
	ns, q, now := yieldThenResume(t, "stored", 2)
	j := endRunning(t, q, now, ns, "stored", corev1.PodSucceeded, map[string]string{c4v1.AnnotationOutputTree: resumeV1})
	if j.Status.Phase != "Succeeded" {
		t.Fatalf("phase %s", j.Status.Phase)
	}
	// As an earlier version stored it: the succeeded unit's view still there.
	j.Status.Resume = map[string]string{"0": resumeV1}
	if err := k8s.Status().Update(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	q2 := &Queue{Client: k8s, Policy: q.Policy, Cfg: q.Cfg, Log: q.Log, Now: q.Now, Stores: q.Stores}
	tick(t, q2)
	annotate(t, get(t, ns, "stored"), c4v1.AnnotationRequeue, "r1:0")
	tick(t, q2)
	tick(t, q2)
	if attempt, rv, mounts, ok := resumeMounts(t, ns, "stored"); !ok || mounts || rv != "" {
		t.Fatalf("a requeued unit a stored status said had succeeded: released %v, attempt %s, mounts the resume view %v, C4_RESUME_VIEW %q", ok, attempt, mounts, rv)
	}
}
