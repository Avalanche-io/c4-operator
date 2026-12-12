package controller

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A Materialization's source must exist: `configMapKeyRef.optional: true`
// is refused where it is written. The controller reads the ConfigMap's name
// and key itself and never honoured `optional`, and a Materialization
// whose c4m is absent has nothing to materialize. Absent or false passes.
func TestAMaterializationsSourceIsNotOptional(t *testing.T) {
	ctx := context.Background()
	ns := "default"
	yes, no := true, false
	for _, c := range []struct {
		optional *bool
		refused  bool
	}{{&yes, true}, {&no, false}, {nil, false}} {
		m := &c4v1.Materialization{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "src-" + unique()},
			Spec: c4v1.MaterializationSpec{Source: c4v1.ManifestSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: "tree"}, Key: "tree.c4m", Optional: c.optional}}},
		}
		err := k8s.Create(ctx, m)
		if err == nil {
			t.Cleanup(func() { k8s.Delete(context.Background(), m) })
		}
		switch {
		case c.refused && (err == nil || !strings.Contains(err.Error(), "must exist")):
			t.Errorf("optional %v: %v, want a refusal saying the source must exist", *c.optional, err)
		case !c.refused && err != nil:
			t.Errorf("optional %v: refused: %v", c.optional, err)
		}
	}
}
