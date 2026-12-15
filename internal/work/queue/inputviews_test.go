package queue

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Avalanche-io/c4"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// resolvedAs marks a Materialization resolved to view at its current
// generation, as the controller does when it reaches Ready.
func resolvedAs(t *testing.T, ns, name, view string) {
	t.Helper()
	var m c4v1.Materialization
	if err := k8s.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, &m); err != nil {
		t.Fatal(err)
	}
	m.Status.ViewID, m.Status.Phase, m.Status.ObservedGeneration = view, c4v1.PhaseReady, m.Generation
	if err := k8s.Status().Update(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
}

// A job's input view is taken only from a resolution that is Ready at the
// Materialization's current generation. A status that still names a view
// after its resolve failed, or after its spec changed and before the
// controller resolved it again, names a view nothing mounts, and is never
// matched against what earlier work read: no unit is reused on it.
func TestAnInputViewIsTakenOnlyFromAReadyResolution(t *testing.T) {
	for _, stale := range []string{"failed", "spec changed"} {
		t.Run(stale, func(t *testing.T) {
			ns, q, now := derivationFarm(t, true)
			ctx := context.Background()
			q.book("namespace/" + ns).VerifyRate = 1e-12 // no sampled re-run
			same := func(i int) string { return c4.Identify(strings.NewReader(fmt.Sprintf("frame-%d", i))).String() }
			for _, name := range []string{"v1", "v2"} {
				if err := k8s.Create(ctx, exactJob(ns, name, *now)); err != nil {
					t.Fatal(err)
				}
				runAll(t, q, now, ns, name, 5*time.Minute, same)
			}
			if d := get(t, ns, "v2").Status.Derivation; d == nil || !d.Verified {
				t.Fatalf("not verified: %+v", d)
			}
			var m c4v1.Materialization
			if err := k8s.Get(ctx, types.NamespacedName{Namespace: ns, Name: "plates"}, &m); err != nil {
				t.Fatal(err)
			}
			switch stale {
			case "failed":
				// The status of a resolve that failed, still naming the
				// view the verified work read.
				m.Status.Phase = c4v1.PhaseFailed
				if err := k8s.Status().Update(ctx, &m); err != nil {
					t.Fatal(err)
				}
			case "spec changed":
				// Re-pointed; the controller hasn't resolved it again.
				patch := client.MergeFrom(m.DeepCopy())
				m.Spec.Source.ID = c4.Identify(strings.NewReader("other plates")).String()
				if err := k8s.Patch(ctx, &m, patch); err != nil {
					t.Fatal(err)
				}
			}
			if err := k8s.Create(ctx, exactJob(ns, "v3", *now)); err != nil {
				t.Fatal(err)
			}
			tick(t, q)
			tick(t, q)
			if got := get(t, ns, "v3"); got.Status.Units.Reused != 0 {
				t.Errorf("v3, its input's status %s: %d units reused (%q) from a view nothing resolved for it", stale, got.Status.Units.Reused, got.Status.Reused)
			}
		})
	}
}
