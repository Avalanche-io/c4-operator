package queue

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Avalanche-io/c4-operator/internal/node"
)

// node.AnnotatePod names the pod it means by its UID, and the API server
// checks it as it writes. This holds the helper to the server's own
// answers, which it rests on: a patch naming another UID than the pod
// that now has the name is refused (422 Invalid, its cause on
// metadata.uid), so that pod is not written and the helper says gone; a
// patch naming the pod's own UID is written; a name no pod has is gone.
// If the server ever answers otherwise, this fails, not the farm silently.
func TestAnnotatePodNamesThePodItMeans(t *testing.T) {
	ctx := context.Background()
	mk := func() *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "annotate-pod"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}}}
		if err := k8s.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := mk()
	if err := k8s.Delete(ctx, a, client.GracePeriodSeconds(0)); err != nil {
		t.Fatal(err)
	}
	b := mk()
	t.Cleanup(func() { k8s.Delete(context.Background(), b, client.GracePeriodSeconds(0)) })
	read := func() map[string]string {
		var got corev1.Pod
		if err := k8s.Get(ctx, types.NamespacedName{Namespace: "default", Name: "annotate-pod"}, &got); err != nil {
			t.Fatal(err)
		}
		return got.Annotations
	}
	gone, err := node.AnnotatePod(ctx, k8s, "default", "annotate-pod", string(a.UID), map[string]string{"k": "for a"})
	if !gone || err != nil || read()["k"] != "" {
		t.Fatalf("a patch naming the replaced pod's UID: gone %v, err %v, written %q", gone, err, read()["k"])
	}
	gone, err = node.AnnotatePod(ctx, k8s, "default", "annotate-pod", string(b.UID), map[string]string{"k": "for b"})
	if gone || err != nil || read()["k"] != "for b" {
		t.Fatalf("a patch naming the pod's own UID: gone %v, err %v, written %q", gone, err, read()["k"])
	}
	gone, err = node.AnnotatePod(ctx, k8s, "default", "no-such-pod", string(a.UID), map[string]string{"k": "x"})
	if !gone || err != nil {
		t.Fatalf("a name no pod has: gone %v, err %v", gone, err)
	}
}
