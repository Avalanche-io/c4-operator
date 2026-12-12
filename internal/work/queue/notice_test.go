package queue

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/yaml"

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

// A burst Pool whose provider this manager runs no actuator for is told so
// on the Pool, once per generation: its capacity requests are never
// provisioned, and a stored karpenter Pool (written before the API
// refused the value) passes every write that leaves its provider alone. A
// Pool whose provider runs, or with no burst, is told nothing; a queue
// that doesn't know its actuators says nothing.
func TestABurstPoolWithNoActuatorIsTold(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	clientgoscheme.AddToScheme(scheme)
	c4v1.AddToScheme(scheme)
	kc := fake.NewClientBuilder().WithScheme(scheme).Build()
	q := &Queue{Client: kc, Log: zap.New(zap.WriteTo(&bytes.Buffer{})), Actuators: map[string]bool{"provisioning-request": true}}
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	burst := func(name, provider string) c4v1.Pool {
		return c4v1.Pool{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name), Generation: 1},
			Spec: c4v1.PoolSpec{Burst: &c4v1.PoolBurst{Provider: provider}}}
	}
	pools := []c4v1.Pool{burst("kp", "karpenter"), burst("ks", "kind-sim"), burst("pr", "provisioning-request"),
		{ObjectMeta: metav1.ObjectMeta{Name: "plain", Generation: 1}}}
	q.notePools(ctx, pools, now)
	q.notePools(ctx, pools, now.Add(time.Minute))
	var l corev1.EventList
	if err := kc.List(ctx, &l); err != nil {
		t.Fatal(err)
	}
	told := map[string]string{}
	for _, e := range l.Items {
		if e.InvolvedObject.Kind != "Pool" || e.Reason != "NoActuator" || e.Type != corev1.EventTypeWarning {
			t.Fatalf("an event: %+v", e)
		}
		told[e.InvolvedObject.Name] = e.Message
	}
	if len(l.Items) != 2 || !strings.Contains(told["kp"], `"karpenter"`) || !strings.Contains(told["kp"], "it runs: provisioning-request") || told["ks"] == "" {
		t.Fatalf("told %d: %v, want kp and ks once each", len(l.Items), told)
	}
	quiet := &Queue{Client: fake.NewClientBuilder().WithScheme(scheme).Build(), Log: q.Log}
	quiet.notePools(ctx, pools, now)
	var none corev1.EventList
	quiet.Client.List(ctx, &none)
	if len(none.Items) != 0 {
		t.Fatalf("a queue that doesn't know its actuators said %d things", len(none.Items))
	}
}

// The date the typed escalation goes is stated twice where it matters: in
// the queue's notice (escalationGoes) and in the Project CRD's refusal.
// They agree.
func TestTheEscalationDateIsTheCRDs(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "crd", "c4.avalanche.io_projects.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(b, &crd); err != nil {
		t.Fatal(err)
	}
	var msg string
	// the rule sits on spec.work (a stored Project meets it only when
	// spec.work changes)
	for _, r := range crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["work"].XValidations {
		if strings.Contains(r.Message, "spec.work.escalation is refused") {
			msg = r.Message
		}
	}
	if msg == "" || !strings.Contains(msg, escalationGoes) {
		t.Fatalf("the CRD's refusal %q, the queue's date %s", msg, escalationGoes)
	}
}

// A Project that names a sharing group without isolation Shared keeps a
// partition of its own: the group is not used, and nothing said so (the
// CRD refuses Shared without a group, not a group without Shared). It is
// told once per generation, in the words of what is true; a Project with
// both, or with neither, is told nothing. Not refused: whether naming a
// group alone should be the consent to share is the maintainer's to say.
func TestASharingGroupWithoutSharedIsTold(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	clientgoscheme.AddToScheme(scheme)
	c4v1.AddToScheme(scheme)
	kc := fake.NewClientBuilder().WithScheme(scheme).Build()
	q := &Queue{Client: kc, Log: zap.New(zap.WriteTo(&bytes.Buffer{}))}
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	alone := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "alone", UID: "p1", Generation: 1}, Spec: c4v1.ProjectSpec{SharingGroup: "studio"}}
	both := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "both", UID: "p2", Generation: 1}, Spec: c4v1.ProjectSpec{Isolation: c4v1.IsolationShared, SharingGroup: "studio"}}
	neither := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "neither", UID: "p3", Generation: 1}}
	q.noteProjects(ctx, []c4v1.Project{alone, both, neither}, now)
	q.noteProjects(ctx, []c4v1.Project{alone, both, neither}, now.Add(time.Minute))
	var l corev1.EventList
	if err := kc.List(ctx, &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 1 {
		t.Fatalf("%d events, want 1 (for alone only): %+v", len(l.Items), l.Items)
	}
	// One Project told two things hears both: each reason is its own notice.
	two := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "two", UID: "p4", Generation: 1}, Spec: c4v1.ProjectSpec{SharingGroup: "studio",
		Work: &c4v1.ProjectWork{Escalation: &c4v1.ProjectEscalation{PressAfter: &metav1.Duration{Duration: time.Hour}}}}}
	q.noteProjects(ctx, []c4v1.Project{two}, now)
	var l2 corev1.EventList
	kc.List(ctx, &l2)
	reasons := map[string]bool{}
	for _, e := range l2.Items {
		if e.InvolvedObject.Name == "two" {
			reasons[e.Reason] = true
		}
	}
	if !reasons["SharingGroupNotUsed"] || !reasons["TypedEscalation"] {
		t.Fatalf("a Project told two things heard %v", reasons)
	}
	e := l.Items[0]
	if e.InvolvedObject.Name != "alone" || e.Type != corev1.EventTypeWarning || e.Reason != "SharingGroupNotUsed" ||
		!strings.Contains(e.Message, `"studio"`) || !strings.Contains(e.Message, "partition of its own") {
		t.Fatalf("the event: %+v", e)
	}
}
