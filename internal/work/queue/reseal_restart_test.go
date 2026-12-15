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

// Across a requeue and a restart: right after the requeue's status write,
// status names no record (none of an output the job no longer reports),
// and a queue started afresh between the requeue and the second end still
// seals the second end, with a record of the output the job has then.
func TestARequeuedJobIsSealedAgainAcrossARestart(t *testing.T) {
	ns, q, now, st := graphFarm(t)
	ctx := context.Background()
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
	end := func(q *Queue, p *corev1.Pod, content string) *c4v1.WorkJob {
		t.Helper()
		*now = now.Add(time.Minute)
		finish(t, p, corev1.PodSucceeded, *now, 50*time.Second, map[string]string{c4v1.AnnotationOutputTree: viewID(content),
			c4v1.AnnotationOutputChangeset: writeChangeset(t, st, "frame.exr", content)})
		tick(t, q)
		tick(t, q)
		return get(t, ns, "restart")
	}

	first := end(q, capturedJob(t, ns, q, now, "restart"), "the first run's frame")
	if first.Status.Phase != "Succeeded" || first.Status.Output == nil || sealedOutput(first.Status.Output.Record) != first.Status.Output.View {
		t.Fatalf("first end: phase %s, output %+v", first.Status.Phase, first.Status.Output)
	}

	// (a) The requeue's first status write names no record.
	annotate(t, first, c4v1.AnnotationRequeue, "r1:0")
	tick(t, q)
	reopened := get(t, ns, "restart")
	if reopened.Status.Phase == "Succeeded" || reopened.Status.Output != nil && reopened.Status.Output.Record != "" {
		t.Fatalf("after the requeue: phase %s, record %+v", reopened.Status.Phase, reopened.Status.Output)
	}

	// (b) The manager restarts between the requeue and the second end.
	q2 := &Queue{Client: k8s, Policy: q.Policy, Cfg: q.Cfg, Log: q.Log, Now: q.Now, Stores: q.Stores, Signer: q.Signer}
	tick(t, q2)
	var again *corev1.Pod
	for _, p := range unitPods(t, ns, "restart") {
		if p.Status.Phase == "" || p.Status.Phase == corev1.PodPending {
			again = &p
		}
	}
	if again == nil {
		t.Fatalf("after the restart the requeued unit is not out: %v", get(t, ns, "restart").Status.UnitStates)
	}
	second := end(q2, again, "the second run's frame")
	if second.Status.Phase != "Succeeded" || second.Status.Output == nil || second.Status.Output.Record == "" {
		t.Fatalf("second end, after a restart: phase %s, output %+v", second.Status.Phase, second.Status.Output)
	}
	if got := sealedOutput(second.Status.Output.Record); got != second.Status.Output.View || got == first.Status.Output.View {
		t.Errorf("second end, after a restart: the record seals %s, the job reports %s (first output %s)",
			got, second.Status.Output.View, first.Status.Output.View)
	}
}
