package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/work/class"
)

// capturedJob is a one-unit job with a writable input (its unit must be
// captured), its pod released and bound to the farm's node.
func capturedJob(t *testing.T, ns string, q *Queue, now *time.Time, name string) *corev1.Pod {
	t.Helper()
	j := job(ns, name, "render", "cpu-"+ns, map[string]string{"frames": "1", "estimateSeconds": "60"}, now.Add(time.Hour))
	j.Spec.Inputs = []c4v1.WorkInput{{Materialization: "out", MountPath: "/out"}}
	if err := k8s.Create(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	return boundPod(t, ns, name, ns+"-cpu-0")
}

// A unit that must be captured is done only on its node's capture report
// (the output-tree annotation): the API's own word for succeeded is "the
// output is added and recorded". Before, a unit whose node never reported
// counted as done once a timer ran out, with its output missing from the
// job's. Now it waits for the report, however long that takes.
func TestACapturedUnitIsDoneOnlyOnItsNodesReport(t *testing.T) {
	ns, q, now, st := graphFarm(t)
	p := capturedJob(t, ns, q, now, "slow")
	*now = now.Add(time.Minute)
	finish(t, p, corev1.PodSucceeded, *now, 50*time.Second, nil)
	tick(t, q)
	*now = now.Add(time.Hour)
	tick(t, q)
	tick(t, q)
	if s := get(t, ns, "slow").Status; s.Phase == "Succeeded" || s.UnitStates["egress"] != "0" || s.Interrupted != 0 {
		t.Fatalf("an hour with no capture report: phase %s, %v, interrupted %d", s.Phase, s.UnitStates, s.Interrupted)
	}
	// The report lands: now it is done, with its output.
	annotatePod(t, p, map[string]string{c4v1.AnnotationOutputTree: viewID("slow"),
		c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "frame.exr", "a frame")})
	tick(t, q)
	tick(t, q)
	got := get(t, ns, "slow")
	if files := outputFiles(t, st, got); got.Status.Phase != "Succeeded" || len(files) != 1 || files[0] != "frame.exr" {
		t.Fatalf("after the report: phase %s, output %v", got.Status.Phase, files)
	}
}

// A unit whose node is gone before it reported its capture lost its
// output: the farm lost the work, an interruption (OutputNotCaptured). Its
// attempt is given back and it runs again.
func TestAnUncapturedUnitWhoseNodeIsGoneRunsAgain(t *testing.T) {
	ns, q, now, _ := graphFarm(t)
	ctx := context.Background()
	p := capturedJob(t, ns, q, now, "lost")
	// A finalizer that isn't the queue's keeps the finished pod listed
	// after the queue lets it go, as a slow delete would.
	p.Finalizers = append(p.Finalizers, "test.c4.avalanche.io/hold")
	if err := k8s.Update(ctx, p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var held corev1.Pod
		if k8s.Get(context.Background(), client.ObjectKeyFromObject(p), &held) == nil {
			held.Finalizers = nil
			k8s.Update(context.Background(), &held)
		}
	})
	*now = now.Add(time.Minute)
	finish(t, p, corev1.PodSucceeded, *now, 50*time.Second, nil)
	tick(t, q)
	var n corev1.Node
	if err := k8s.Get(ctx, types.NamespacedName{Name: ns + "-cpu-0"}, &n); err != nil {
		t.Fatal(err)
	}
	if err := k8s.Delete(ctx, &n); err != nil {
		t.Fatal(err)
	}
	// Another node of the pool, for the unit to run again on.
	other := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: ns + "-cpu-1", Labels: map[string]string{"pool": ns + "-cpu"}}}
	if err := k8s.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	other.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}
	if err := k8s.Status().Update(ctx, other); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { k8s.Delete(context.Background(), other) })
	tick(t, q)
	tick(t, q)
	s := get(t, ns, "lost").Status
	if s.Phase == "Succeeded" || len(s.UnitStates["succeeded"]) > 0 {
		t.Fatalf("a unit whose node is gone with its output counted as done: phase %s, %v", s.Phase, s.UnitStates)
	}
	if s.Interrupted != 1 || s.Interruptions[0].Reason != "OutputNotCaptured" || s.Interruptions[0].Node != ns+"-cpu-0" || s.Attempts != "" {
		t.Fatalf("not an interruption: %d %+v, attempts %q", s.Interrupted, s.Interruptions, s.Attempts)
	}
	// The old pod is still listed: it is recorded once, however many ticks
	// see it.
	tick(t, q)
	tick(t, q)
	if s := get(t, ns, "lost").Status; s.Interrupted != 1 {
		t.Fatalf("the lost output was recorded again: %d %+v", s.Interrupted, s.Interruptions)
	}
	var again []corev1.Pod
	for _, pod := range unitPods(t, ns, "lost") {
		if pod.UID != p.UID {
			again = append(again, pod)
		}
	}
	if len(again) != 1 || again[0].Annotations[c4v1.AnnotationAttempt] != "1" {
		t.Fatalf("not run again as attempt 1: %v", unitsOf(again))
	}
}

// A unit whose node reported its capture with no changeset changed
// nothing, and is done.
func TestACapturedUnitThatChangedNothingIsDone(t *testing.T) {
	ns, q, now, _ := graphFarm(t)
	p := capturedJob(t, ns, q, now, "nochange")
	*now = now.Add(time.Minute)
	finish(t, p, corev1.PodSucceeded, *now, 50*time.Second, map[string]string{c4v1.AnnotationOutputTree: viewID("unchanged")})
	tick(t, q)
	if s := get(t, ns, "nochange").Status; s.Phase != "Succeeded" || s.Interrupted != 0 {
		t.Fatalf("a captured unit that changed nothing: phase %s, interrupted %d", s.Phase, s.Interrupted)
	}
}

// annotatePod plays a node daemon writing annotations on a finished pod.
func annotatePod(t *testing.T, p *corev1.Pod, ann map[string]string) {
	t.Helper()
	ctx := context.Background()
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(p.DeepCopy())
	for k, v := range ann {
		p.Annotations[k] = v
	}
	if err := k8s.Patch(ctx, p, patch); err != nil {
		t.Fatal(err)
	}
}

// A failed capture's error, noted by the node, is part of the unit's
// egress.
func TestEgressCarriesAFailedCapturesError(t *testing.T) {
	p := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodSucceeded}}
	p.Annotations = map[string]string{c4v1.AnnotationEgress: `{"bytes":0,"of":0,"error":"store refused the upload"}`}
	if e := EgressOf(p); e == nil || e.Error != "store refused the upload" || e.Sealed {
		t.Fatalf("egress %+v", e)
	}
}

// A unit waiting for its capture, whose node noted a failed capture, needs
// a person: its output is not kept until whatever refused it is fixed. The
// job says so where a person looks (the NeedsPerson condition, which the
// HUD shows), with the node's error, and stops saying it once the capture
// lands. Before, the error was only in the pod's egress note.
func TestAFailedCaptureNeedsAPerson(t *testing.T) {
	ns, q, now, st := graphFarm(t)
	p := capturedJob(t, ns, q, now, "refused")
	*now = now.Add(time.Minute)
	finish(t, p, corev1.PodSucceeded, *now, 50*time.Second, nil)
	tick(t, q)
	if c := meta.FindStatusCondition(get(t, ns, "refused").Status.Conditions, c4v1.ConditionNeedsPerson); c != nil {
		t.Fatalf("waiting with no error: %s %s", c.Reason, c.Message)
	}
	annotatePod(t, p, map[string]string{c4v1.AnnotationEgress: `{"error":"store refused the upload: quota exceeded"}`})
	*now = now.Add(statusEvery) // a change only to conditions is written at most this often
	tick(t, q)
	c := meta.FindStatusCondition(get(t, ns, "refused").Status.Conditions, c4v1.ConditionNeedsPerson)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != c4v1.NeedsCapture || !strings.Contains(c.Message, "quota exceeded") ||
		!strings.HasPrefix(c.Message, "unit ") {
		t.Fatalf("a failed capture: %+v", c)
	}
	// The node tries again and the capture lands: done, and nobody is
	// needed.
	annotatePod(t, p, map[string]string{c4v1.AnnotationEgress: `{"bytes":7,"of":7}`, c4v1.AnnotationOutputTree: viewID("refused"),
		c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "frame.exr", "a frame")})
	tick(t, q)
	tick(t, q)
	got := get(t, ns, "refused")
	if c := meta.FindStatusCondition(got.Status.Conditions, c4v1.ConditionNeedsPerson); got.Status.Phase != "Succeeded" || c != nil {
		t.Fatalf("after the capture: phase %s, needs %+v", got.Status.Phase, c)
	}
}

// A capture error never takes the place of another reason a person is
// needed: each of those has an action in the farm and an incident of its
// own, and a capture is fixed outside it. Here, a job with no plan.
func TestACaptureErrorTakesNoOtherReasonsPlace(t *testing.T) {
	plan := &class.Plan{Units: []class.Unit{{Index: 0, Label: "1001", Slots: 1}}}
	for _, c := range []struct {
		plan *class.Plan
		want string
	}{{nil, c4v1.NeedsStuck}, {plan, c4v1.NeedsCapture}} {
		v := &view{job: &c4v1.WorkJob{}, mem: &jobMem{plan: c.plan}, captureErr: map[int]string{0: "store refused the upload"}}
		var st c4v1.WorkJobStatus
		needsPerson(&st, v, nil, 0, 0, "", "", 1)
		got := meta.FindStatusCondition(st.Conditions, c4v1.ConditionNeedsPerson)
		if got == nil || got.Reason != c.want {
			t.Errorf("plan %v: NeedsPerson %+v, want reason %s", c.plan != nil, got, c.want)
		}
		if c.want == c4v1.NeedsCapture && !strings.HasPrefix(got.Message, "unit 1001's output") {
			t.Errorf("the message doesn't name the unit: %s", got.Message)
		}
	}
}

// A unit waiting for its capture whose node says, by a CaptureStranded
// event naming the pod as its related object, that it kept the output and
// could not capture it (its record of the volume won't read, or there is
// none), needs a person, with the node's message. Another pod's event
// changes nothing, and once raised the condition stays when the event goes
// (events expire). Before, such a unit waited as finishing with nobody
// told.
func TestAStrandedCaptureNeedsAPerson(t *testing.T) {
	ns, q, now, _ := graphFarm(t)
	q.Events = k8s
	p := capturedJob(t, ns, q, now, "stranded")
	*now = now.Add(time.Minute)
	finish(t, p, corev1.PodSucceeded, *now, 50*time.Second, nil)
	ctx := context.Background()
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
		t.Fatal(err)
	}
	event := func(name string, uid types.UID) *corev1.Event {
		ev := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: ns + "-" + name},
			InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "Node", Name: "w1"},
			Related:        &corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", UID: uid},
			Type:           corev1.EventTypeWarning, Reason: "CaptureStranded",
			Message: "on node w1, volume vol-1 of pod UID " + string(uid) + ": the node's record of it could not be read, so nothing was captured; it is kept, untouched, at /var/lib/c4/p/show/vols/vol-1/upper. Copy it out from the node to keep it."}
		if err := k8s.Create(ctx, ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
	needs := func() *metav1.Condition {
		*now = now.Add(statusEvery)
		tick(t, q)
		return meta.FindStatusCondition(get(t, ns, "stranded").Status.Conditions, c4v1.ConditionNeedsPerson)
	}

	event("other", "some-other-pod")
	if c := needs(); c != nil {
		t.Fatalf("another pod's event: %s %s", c.Reason, c.Message)
	}
	mine := event("mine", p.UID)
	c := needs()
	if c == nil || c.Reason != c4v1.NeedsCapture || !strings.Contains(c.Message, "kept, untouched, at /var/lib/c4/p/show/vols/vol-1/upper") {
		t.Fatalf("a stranded capture: %+v", c)
	}
	if err := k8s.Delete(ctx, mine); err != nil { // it expired
		t.Fatal(err)
	}
	if c := needs(); c == nil || c.Reason != c4v1.NeedsCapture {
		t.Fatalf("after the event went: %+v", c)
	}
}
