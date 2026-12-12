package queue

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A Project that still stores a typed spec.work.escalation (written before
// the API refused it) is told on the Project, once per generation, which
// keys of spec.work.policy.values to move its values to and when the
// field goes: a stored value keeps passing every write that leaves the
// spec alone, so a refusal on write alone would never tell its owner. A
// Project without one is told nothing.
func TestAStoredTypedEscalationIsToldOncePerGeneration(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	clientgoscheme.AddToScheme(scheme)
	c4v1.AddToScheme(scheme)
	kc := fake.NewClientBuilder().WithScheme(scheme).Build()
	q := &Queue{Client: kc, Log: zap.New(zap.WriteTo(&bytes.Buffer{}))}
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	typed := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show", UID: "p1", Generation: 3}, Spec: c4v1.ProjectSpec{
		Work: &c4v1.ProjectWork{Escalation: &c4v1.ProjectEscalation{PressAfter: &metav1.Duration{Duration: time.Hour}}}}}
	plain := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "other", UID: "p2", Generation: 1}}
	events := func() []corev1.Event {
		var l corev1.EventList
		if err := kc.List(ctx, &l); err != nil {
			t.Fatal(err)
		}
		return l.Items
	}

	q.noteProjects(ctx, []c4v1.Project{typed, plain}, now)
	q.noteProjects(ctx, []c4v1.Project{typed, plain}, now.Add(time.Minute))
	evs := events()
	if len(evs) != 1 {
		t.Fatalf("after two ticks of one generation: %d events, want 1", len(evs))
	}
	e := evs[0]
	if e.InvolvedObject.Kind != "Project" || e.InvolvedObject.Name != "show" || e.Reason != "TypedEscalation" || e.Type != corev1.EventTypeWarning ||
		!strings.Contains(e.Message, "spec.work.policy.values") || !strings.Contains(e.Message, "escalation.recheck.minInterval") || !strings.Contains(e.Message, "2027-01-12") {
		t.Fatalf("the event: %+v", e)
	}

	typed.Generation = 4 // its owner changed the spec, and the typed field is still there
	q.noteProjects(ctx, []c4v1.Project{typed, plain}, now.Add(2*time.Minute))
	if n := len(events()); n != 2 {
		t.Fatalf("after a new generation: %d events, want 2", n)
	}
}
