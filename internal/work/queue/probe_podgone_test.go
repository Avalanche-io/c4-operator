package queue

// Measurements, not tests: each prints what the API server did, then
// fails on purpose so CI prints its output (only a failed test's output
// reaches the job log). They answer two questions a design waits on: whether a
// grace-0 DELETE removes a scheduled unit pod from the API at once (so the
// node's capture of it finds no pod to record on), and whether a merge
// patch carrying a different metadata.uid is refused (so a write can name
// the pod it means without a Get first). This file is not meant to land.

import (
	"context"
	"encoding/json"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func probePod(t *testing.T, name, node string) *corev1.Pod {
	t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "c", Image: "x"}}}}
	if err := k8s.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProbeGraceZeroDeleteOfAScheduledPod(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		opts []client.DeleteOption
	}{
		{"probe-grace0", []client.DeleteOption{client.GracePeriodSeconds(0)}},
		{"probe-default", nil},
	} {
		p := probePod(t, tc.name, "n1")
		if err := k8s.Delete(ctx, p, tc.opts...); err != nil {
			t.Fatal(err)
		}
		var got corev1.Pod
		err := k8s.Get(ctx, types.NamespacedName{Namespace: "default", Name: tc.name}, &got)
		t.Logf("PROBE %s (nodeName n1): get after delete: err=%v deletionTimestamp=%v", tc.name, err, got.DeletionTimestamp)
	}
	t.Errorf("PROBE: a measurement, printed by failing; not a fault in the code")
}

func TestProbeMergePatchWithADifferentUID(t *testing.T) {
	ctx := context.Background()
	a := probePod(t, "probe-uid", "")
	if err := k8s.Delete(ctx, a, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}
	b := probePod(t, "probe-uid", "")
	patch := func(uid types.UID, name string) error {
		body, _ := json.Marshal(map[string]any{"metadata": map[string]any{"uid": uid, "annotations": map[string]string{"k": string(uid)}}})
		return k8s.Patch(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name}}, client.RawPatch(types.MergePatchType, body))
	}
	t.Logf("PROBE uid: a=%s b=%s (same name, a deleted)", a.UID, b.UID)
	t.Logf("PROBE uid: merge patch naming a's uid: err=%v", patch(a.UID, "probe-uid"))
	var got corev1.Pod
	k8s.Get(ctx, types.NamespacedName{Namespace: "default", Name: "probe-uid"}, &got)
	t.Logf("PROBE uid: after it, b's annotation k=%q uid=%s", got.Annotations["k"], got.UID)
	t.Logf("PROBE uid: merge patch naming b's uid: err=%v", patch(b.UID, "probe-uid"))
	k8s.Get(ctx, types.NamespacedName{Namespace: "default", Name: "probe-uid"}, &got)
	t.Logf("PROBE uid: after it, b's annotation k=%q", got.Annotations["k"])
	t.Logf("PROBE uid: merge patch of a name that is not there: err=%v", patch(a.UID, "probe-none"))
	t.Errorf("PROBE: a measurement, printed by failing; not a fault in the code")
}

// Does a finalizer hold a scheduled pod's object through a grace-0
// DELETE, and does removing it then let the object go?
func TestProbeFinalizerHoldsAGraceZeroDelete(t *testing.T) {
	ctx := context.Background()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "probe-fin", Finalizers: []string{"c4.avalanche.io/probe"}},
		Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "c", Image: "x"}}}}
	if err := k8s.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := k8s.Delete(ctx, p, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}
	var got corev1.Pod
	err := k8s.Get(ctx, types.NamespacedName{Namespace: "default", Name: "probe-fin"}, &got)
	t.Logf("PROBE fin: get after a grace-0 delete: err=%v deletionTimestamp=%v finalizers=%v", err, got.DeletionTimestamp, got.Finalizers)
	if err == nil {
		got.Annotations = map[string]string{"k": "written while terminating"}
		t.Logf("PROBE fin: an annotation written while it is held: err=%v", k8s.Update(ctx, &got))
		k8s.Get(ctx, types.NamespacedName{Namespace: "default", Name: "probe-fin"}, &got)
		got.Finalizers = nil
		t.Logf("PROBE fin: the finalizer removed: err=%v", k8s.Update(ctx, &got))
		err = k8s.Get(ctx, types.NamespacedName{Namespace: "default", Name: "probe-fin"}, &got)
		t.Logf("PROBE fin: get after that: err=%v", err)
	}
	t.Errorf("PROBE: a measurement, printed by failing; not a fault in the code")
}
