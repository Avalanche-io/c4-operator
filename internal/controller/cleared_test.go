package controller

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A Materialization whose status is cleared (observedGeneration 0, which
// is how migrate-pin asks for each Materialization naming a renamed view
// to resolve again) is resolved again by the running controller, with no
// restart. Before, a status write woke nothing, so it stayed cleared and
// unmountable (the node wants observedGeneration to match) until the
// operator restarted.
func TestAClearedMaterializationIsResolvedAgain(t *testing.T) {
	st := newStore(t)
	v := st.ingest(t, show("cleared"))
	ns := newNamespace(t, "cleared")
	putProject(t, ns, []string{ns}, st, "", nil)
	ctx := context.Background()
	putMat(t, ns, "plates", byID(v.ID))
	waitMat(t, ns, "plates", c4v1.PhaseReady, "Ready")
	// Let what its creation queued (the Project's and its own create
	// events) run out first, as the time before a migration does: a
	// reconcile still queued would resolve it again by chance.
	time.Sleep(3 * time.Second)
	var m c4v1.Materialization
	key := types.NamespacedName{Namespace: ns, Name: "plates"}
	if err := k8s.Get(ctx, key, &m); err != nil {
		t.Fatal(err)
	}
	patch := client.MergeFrom(m.DeepCopy())
	m.Status.ObservedGeneration = 0
	if err := k8s.Status().Patch(ctx, &m, patch); err != nil {
		t.Fatal(err)
	}
	// Read from the server, not the manager's cache, which can still hold
	// the status from before the clear.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if err := direct.Get(ctx, key, &m); err != nil {
			t.Fatal(err)
		}
		if m.Status.ObservedGeneration == m.Generation && m.Status.Phase == c4v1.PhaseReady {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("cleared, it was not resolved again: phase %s, observedGeneration %d of %d", m.Status.Phase, m.Status.ObservedGeneration, m.Generation)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
