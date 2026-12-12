package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
)

// refusingSpec is the API server refusing any change to one stored
// Project's spec, as it does once a rule on the whole spec is added that
// the stored Project breaks (a Shared Project with no sharingGroup): the
// rule is ratcheted, so the Project keeps working until its spec is next
// changed, and the HUD's grant of a farm tool is such a change.
type refusingSpec struct {
	client.Client
	name  string
	tries *int
}

func (r refusingSpec) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if _, ok := obj.(*c4v1.Project); ok && obj.GetName() == "show-f" {
		return apierrors.NewForbidden(schema.GroupResource{Group: c4v1.GroupVersion.Group, Resource: "projects"}, "show-f", nil)
	}
	if _, ok := obj.(*c4v1.Project); ok && obj.GetName() == r.name {
		*r.tries++
		return apierrors.NewInvalid(schema.GroupKind{Group: c4v1.GroupVersion.Group, Kind: "Project"}, r.name,
			field.ErrorList{field.Invalid(field.NewPath("spec"), "", "a Shared project names a sharingGroup")})
	}
	return r.Client.Patch(ctx, obj, patch, opts...)
}

// One stored Project the API now refuses to change does not stop a farm
// tool reaching the Projects after it: each is granted, the refusing one
// is tried again on the next pass, and the refusal is said once, on that
// Project, with the API's own message. Before, the spread returned at the
// first Project that refused, so every Project after it by name went
// without the tool on every pass, and only a debug log line said so.
// refusalFarm is a tool farm with show-c refusing any change to its spec,
// show-d after it, show-e with no store and show-f forbidden to the HUD,
// and one farm tool published; it returns what a test reads.
func refusalFarm(t *testing.T, beforePublish func(*Server)) (s *Server, granted func(string) bool, said func() int, tries *int) {
	t.Helper()
	s = toolFarm(t)
	ctx := context.Background()
	stores := map[string]*storeurl.Sharded{}
	for _, p := range []string{"show-a", "show-b"} {
		stores[p], _ = s.Stores(ctx, p)
	}
	for _, p := range []string{"show-c", "show-d", "show-f"} {
		st, err := storeurl.OpenSharded([]storeurl.Spec{{Name: "s0", URL: t.TempDir()}}, storeurl.Credentials{})
		if err != nil {
			t.Fatal(err)
		}
		stores[p] = st
	}
	// show-e has no store the HUD can reach, and show-f's patch is
	// forbidden to the HUD: failures of their own, not the API refusing
	// the spec, so neither is said as a refused grant.
	s.Stores = func(_ context.Context, project string) (*storeurl.Sharded, error) { return stores[project], nil }
	own := putTree(t, s, "show-a", notesTool("echo own")).String()
	for _, n := range []string{"show-c", "show-d", "show-e", "show-f"} {
		p := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: n, Generation: 1}, Spec: c4v1.ProjectSpec{Namespaces: []string{n},
			Scope: c4v1.ScopeGrants, Grants: []c4v1.Grant{{Tree: own}}}}
		if err := s.Client.Create(ctx, &p); err != nil {
			t.Fatal(err)
		}
		s.m.projects = append(s.m.projects, p)
	}
	tries = new(int)
	s.Client = refusingSpec{Client: s.Client, name: "show-c", tries: tries}
	if beforePublish != nil {
		beforePublish(s)
	}
	_, v1 := publish(t, s, "admin", "show-a", api.ToolPublishRequest{View: putTree(t, s, "show-a", notesTool("echo hi > out.txt")).String(), Farm: true})
	finishTest(t, s, v1.Test.Job, "Succeeded", map[string]string{"out.txt": "hi"})
	granted = func(n string) bool {
		var p c4v1.Project
		if err := s.Client.Get(ctx, types.NamespacedName{Name: n}, &p); err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(p.Spec.Grants, func(g c4v1.Grant) bool { return g.Tree == v1.View })
	}
	said = func() int {
		l, err := s.Kube.CoreV1().Events(metav1.NamespaceDefault).List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range l.Items {
			if e.InvolvedObject.Name == "show-e" || e.InvolvedObject.Name == "show-f" {
				t.Fatalf("a failure that is not the API refusing the spec was said as a refused grant: %s", e.Message)
			}
			if e.Reason == "ToolGrantRefused" && e.InvolvedObject.Name == "show-c" && e.InvolvedObject.Kind == "Project" &&
				e.Type == "Warning" && strings.Contains(e.Message, "a Shared project names a sharingGroup") {
				n++
			}
		}
		return n
	}

	return s, granted, said, tries
}

func TestOneRefusingProjectDoesNotStopAToolReachingTheRest(t *testing.T) {
	s, granted, said, tries := refusalFarm(t, nil)
	ctx := context.Background()
	s.reconcileFarmTools(ctx, s.current())
	if !granted("show-d") || granted("show-c") {
		t.Fatalf("after one pass: show-d granted %v (want true), show-c granted %v (want false)", granted("show-d"), granted("show-c"))
	}
	if n := said(); n != 1 {
		t.Fatalf("the refusal was said %d times, want once", n)
	}
	before := *tries
	s.reconcileFarmTools(ctx, s.current())
	if *tries <= before {
		t.Fatalf("show-c was not tried again on the next pass (%d tries, then %d)", before, *tries)
	}
	if n := said(); n != 1 {
		t.Fatalf("after a second pass the refusal was said %d times, want once per generation", n)
	}
}

// A notice whose Event could not be made is tried again on the next pass,
// not marked said: it is the only thing at normal log levels that says a
// Project is missing a tool.
func TestARefusalWhoseNoticeFailedIsSaidNextPass(t *testing.T) {
	failed := false
	s, _, said, _ := refusalFarm(t, func(s *Server) {
		s.Kube.(*kfake.Clientset).PrependReactor("create", "events", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if ev := a.(k8stesting.CreateAction).GetObject().(*corev1.Event); ev.Reason == "ToolGrantRefused" && !failed {
				failed = true
				return true, nil, errors.New("the API server timed out")
			}
			return false, nil, nil
		})
	})
	ctx := context.Background()
	if n := said(); n != 0 || !failed {
		t.Fatalf("the first notice's create should have failed: said %d, failed %v", n, failed)
	}
	s.reconcileFarmTools(ctx, s.current())
	if n := said(); n != 1 {
		t.Fatalf("after its create failed, the notice was said %d times on the next pass, want once", n)
	}
	s.reconcileFarmTools(ctx, s.current())
	if n := said(); n != 1 {
		t.Fatalf("a third pass said it again: %d", n)
	}
}
