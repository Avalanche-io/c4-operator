package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A resolution's fields belong to it. A Materialization re-pointed after it
// was Ready, whose new source doesn't reach Ready, shows nothing of the
// tree it resolved before: no earlier view, layers, counts or signed
// record. A resolve that reached a view and found content missing shows
// that view and what is missing, and no record (a record is signed only
// for a view whose every object is present). Only the Ready condition is
// kept, and its reason tells the failures apart.
func TestAResolutionsFieldsBelongToIt(t *testing.T) {
	st := newStore(t)
	vA := st.ingest(t, show("fields-a"))
	other := newStore(t)
	vB := other.ingest(t, map[string]string{"plates/b.exr": "only in the other store"})
	ns := newNamespace(t, "fields")
	putProject(t, ns, []string{ns}, st, "", nil)
	ctx := context.Background()
	repoint := func(name string, src c4v1.ManifestSource) {
		t.Helper()
		var m c4v1.Materialization
		if err := k8s.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
			t.Fatal(err)
		}
		patch := client.MergeFrom(m.DeepCopy())
		m.Spec.Source = src
		if err := k8s.Patch(ctx, &m, patch); err != nil {
			t.Fatal(err)
		}
	}
	onlyReady := func(m *c4v1.Materialization) {
		t.Helper()
		if len(m.Status.Conditions) != 1 || m.Status.Conditions[0].Type != c4v1.ConditionReady {
			t.Errorf("%s: conditions %+v, want Ready alone", m.Name, m.Status.Conditions)
		}
	}
	nothingOf := func(m *c4v1.Materialization) {
		t.Helper()
		s := m.Status
		if s.ViewID != "" || len(s.Layers) != 0 || s.Record != "" || s.Files != 0 || s.Bytes != 0 || s.UniqueObjects != 0 || s.SourceID != "" {
			t.Errorf("%s (%s): still shows a resolution: view %q layers %v record %q files %d bytes %d objects %d source %q",
				m.Name, s.Phase, s.ViewID, s.Layers, s.Record, s.Files, s.Bytes, s.UniqueObjects, s.SourceID)
		}
	}

	putMat(t, ns, "missing", byID(vA.ID))
	ready := waitMat(t, ns, "missing", c4v1.PhaseReady, "Ready")
	onlyReady(ready)
	if ready.Status.Record == "" || ready.Status.ViewID != vA.ID.String() {
		t.Fatalf("ready: view %s record %q", ready.Status.ViewID, ready.Status.Record)
	}
	listing, err := vB.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	repoint("missing", byConfigMap(t, ns, "missing-b", listing))
	m := waitMat(t, ns, "missing", c4v1.PhaseFailed, "ContentMissing")
	onlyReady(m)
	if m.Status.ViewID != vB.ID.String() || m.Status.Record != "" || m.Status.Missing != 1 {
		t.Errorf("content missing: view %s (want %s), record %q (want none), missing %d", m.Status.ViewID, vB.ID, m.Status.Record, m.Status.Missing)
	}

	putMat(t, ns, "unresolved", byID(vA.ID))
	waitMat(t, ns, "unresolved", c4v1.PhaseReady, "Ready")
	repoint("unresolved", byID(vB.ID))
	m = waitMat(t, ns, "unresolved", c4v1.PhaseFailed, "ResolveFailed")
	onlyReady(m)
	nothingOf(m)

	// Its source taken away after it was Ready: Pending, showing nothing
	// of the tree it resolved before.
	own, err := vA.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	putMat(t, ns, "gone", byConfigMap(t, ns, "gone-src", own))
	waitMat(t, ns, "gone", c4v1.PhaseReady, "Ready")
	if err := k8s.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "gone-src"}}); err != nil {
		t.Fatal(err)
	}
	m = waitMat(t, ns, "gone", c4v1.PhasePending, "SourceUnavailable")
	onlyReady(m)
	nothingOf(m)

	// A Materialization stored by an earlier version, with the two
	// conditions it kept beside Ready, loses them at its next status write.
	putMat(t, ns, "stored", byID(vA.ID))
	waitMat(t, ns, "stored", c4v1.PhaseReady, "Ready")
	var old c4v1.Materialization
	if err := k8s.Get(ctx, types.NamespacedName{Namespace: ns, Name: "stored"}, &old); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(old.DeepCopy())
	for _, typ := range []string{"Resolved", "ContentAvailable"} {
		old.Status.Conditions = append(old.Status.Conditions, metav1.Condition{Type: typ, Status: metav1.ConditionTrue, Reason: "Earlier", Message: "an earlier version's", LastTransitionTime: metav1.Now()})
	}
	if err := k8s.Status().Patch(ctx, &old, patch); err != nil {
		t.Fatal(err)
	}
	repoint("stored", byID(vB.ID))
	onlyReady(waitMat(t, ns, "stored", c4v1.PhaseFailed, "ResolveFailed"))
}
