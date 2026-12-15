package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/Avalanche-io/c4"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
)

// The source record is checked whenever it is named, not only when the
// Materialization is created or re-pointed: adding, changing or removing
// the annotation resolves again. A record for another tree, added after
// the Materialization was Ready, is refused as it is at creation; a good
// one is verified and linked; removing it unlinks it.
func TestASourceRecordNamedLaterIsChecked(t *testing.T) {
	st := newStore(t)
	v := st.ingest(t, show("record-later"))
	ns := newNamespace(t, "reclater")
	putProject(t, ns, []string{ns}, st, "", nil)
	ctx := context.Background()
	ingest := map[string]any{"source": "plates"}
	good := signedAs(t, st, provenance.ServiceAccountIdentity(ns, "ingest"), provenance.PredicateIngest,
		[]provenance.Subject{provenance.SubjectFor("view", v.ID)}, ingest)
	other := signedAs(t, st, provenance.ServiceAccountIdentity(ns, "ingest"), provenance.PredicateIngest,
		[]provenance.Subject{provenance.SubjectFor("view", c4.Identify(strings.NewReader("another tree")))}, ingest)
	annotate := func(record string) {
		t.Helper()
		var m c4v1.Materialization
		if err := k8s.Get(ctx, types.NamespacedName{Namespace: ns, Name: "plates"}, &m); err != nil {
			t.Fatal(err)
		}
		patch := client.MergeFrom(m.DeepCopy())
		if record == "" {
			delete(m.Annotations, c4v1.AnnotationSourceRecord)
		} else {
			if m.Annotations == nil {
				m.Annotations = map[string]string{}
			}
			m.Annotations[c4v1.AnnotationSourceRecord] = record
		}
		if err := k8s.Patch(ctx, &m, patch); err != nil {
			t.Fatal(err)
		}
	}

	putMat(t, ns, "plates", byID(v.ID))
	waitMat(t, ns, "plates", c4v1.PhaseReady, "Ready")
	annotate(other)
	m := waitMat(t, ns, "plates", c4v1.PhaseFailed, "SourceRecordInvalid")
	if !strings.Contains(readyMessage(m), "does not name the source") {
		t.Errorf("a record for another tree: %s", readyMessage(m))
	}
	annotate(good)
	m = waitMat(t, ns, "plates", c4v1.PhaseReady, "Ready")
	if m.Status.SourceRecord != good {
		t.Errorf("a good record named later: status.sourceRecord %q, want %q", m.Status.SourceRecord, good)
	}
	annotate("")
	m = waitMat(t, ns, "plates", c4v1.PhaseReady, "Ready")
	for i := 0; i < 100 && m.Status.SourceRecord != ""; i++ {
		time.Sleep(50 * time.Millisecond)
		m = waitMat(t, ns, "plates", c4v1.PhaseReady, "Ready")
	}
	if m.Status.SourceRecord != "" {
		t.Errorf("the record removed: status.sourceRecord still %q", m.Status.SourceRecord)
	}
}
