package queue

import (
	"context"
	"crypto/x509"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/Avalanche-io/c4"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	c4view "github.com/Avalanche-io/c4-operator/internal/view"
)

// A finished job reopened by a requeue is sealed again when it ends: its
// status names a signed record of the output it has now, not of the one it
// had at its first end, so the record's output is the job's (what the
// console's custody view checks). The first record stays in the store, a
// true record of the first end.
func TestARequeuedJobIsSealedAgainWhenItEnds(t *testing.T) {
	ns, q, now, st := graphFarm(t)
	ctx := context.Background()
	// Records are checked at the time they were signed, the farm's clock:
	// run it from the present, inside the test CA's validity.
	*now = time.Now().Truncate(time.Second)
	ca, err := provenance.NewCA(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	sg, err := provenance.NewSigner(ctx, provenance.LocalIssuer(ca, provenance.ComponentIdentity("queue"), time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	q.Signer = sg
	roots := x509.NewCertPool()
	roots.AddCert(ca.Cert)
	sealedOutput := func(record string) string {
		t.Helper()
		id, err := c4.Parse(record)
		if err != nil {
			t.Fatal(err)
		}
		data, err := c4view.ReadObject(st, id)
		if err != nil {
			t.Fatal(err)
		}
		rv, err := provenance.VerifyBundle(data, roots)
		if err != nil {
			t.Fatal(err)
		}
		return rv.Subject("output")
	}
	end := func(p *corev1.Pod, content string) *c4v1.WorkJob {
		t.Helper()
		*now = now.Add(time.Minute)
		finish(t, p, corev1.PodSucceeded, *now, 50*time.Second, map[string]string{c4v1.AnnotationOutputTree: viewID(content),
			c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "frame.exr", content)})
		tick(t, q)
		tick(t, q)
		j := get(t, ns, "again")
		if j.Status.Phase != "Succeeded" || j.Status.Output == nil || j.Status.Output.Record == "" {
			t.Fatalf("after %q: phase %s, output %+v", content, j.Status.Phase, j.Status.Output)
		}
		return j
	}

	first := end(capturedJob(t, ns, q, now, "again"), "the first run's frame")
	if got := sealedOutput(first.Status.Output.Record); got != first.Status.Output.View {
		t.Fatalf("first end: the record seals %s, the job reports %s", got, first.Status.Output.View)
	}

	// A person requeues the unit (the console's "requeue it"), and it runs
	// again, writing other bytes.
	annotate(t, first, c4v1.AnnotationRequeue, "r1:0")
	tick(t, q)
	var again *corev1.Pod
	for _, p := range unitPods(t, ns, "again") {
		if p.Status.Phase == "" || p.Status.Phase == corev1.PodPending {
			again = &p
		}
	}
	if again == nil {
		t.Fatalf("the requeued unit was not released: %v", get(t, ns, "again").Status.UnitStates)
	}
	second := end(again, "the second run's frame")
	if second.Status.Output.View == first.Status.Output.View {
		t.Fatal("the second run left the output as it was, so this shows nothing")
	}
	if got := sealedOutput(second.Status.Output.Record); got != second.Status.Output.View {
		t.Errorf("second end: the record seals %s, the job reports %s (the first end's record is %s)",
			got, second.Status.Output.View, first.Status.Output.Record)
	}
	// The first record is still there, and still of the first end.
	if got := sealedOutput(first.Status.Output.Record); got != first.Status.Output.View {
		t.Errorf("the first record now seals %s", got)
	}
}
