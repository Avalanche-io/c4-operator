package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
)

// A namespace two Projects list belongs to neither (DESIGN 6.1), so it
// gives no rights through either: not to the people of the Project that
// listed it first, and not to the people of the one that listed it
// second. Before, any Project a person saw that listed the namespace let
// them write in it.
func TestANamespaceTwoProjectsListGivesNoRights(t *testing.T) {
	s := farm(t)
	s.m.projects = append(s.m.projects, c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show-c"},
		Spec: c4v1.ProjectSpec{Namespaces: []string{"show-a", "show-c"}}})
	s.m.nsProject = nsOwners(s.m.projects)
	ctx := context.Background()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	for _, c := range []struct {
		who  string
		sees []string
		ns   string
		ok   bool
	}{
		{"ana (show-a)", []string{"show-a"}, "show-a", false},
		{"cy (show-c)", []string{"show-c"}, "show-a", false},
		{"cy (show-c)", []string{"show-c"}, "show-c", true},
		{"bo (show-b)", []string{"show-b"}, "show-b", true},
	} {
		v := *s.expand(&api.Viewer{User: c.who, Role: "artist", Projects: c.sees})
		v.DevBy = devOpen
		err := s.authorize(ctx, r, &v, c.ns, "patch", "workjobs", "x")
		if (err == nil) != c.ok {
			t.Errorf("%s patch workjobs in %s: %v, want allowed %v", c.who, c.ns, err, c.ok)
		}
	}
}

// A unit in a namespace two Projects list belongs to neither Project, so
// a unit with a project grant may act in neither one's namespaces.
func TestAUnitInANamespaceTwoProjectsListHasNoProject(t *testing.T) {
	s := farm(t)
	s.m.projects = append(s.m.projects, c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show-c"},
		Spec: c4v1.ProjectSpec{Namespaces: []string{"show-a", "show-c"}}})
	s.m.nsProject = nsOwners(s.m.projects)
	if got := unitProjects(s.m, "show-a"); len(got) != 0 {
		t.Errorf("a unit in show-a belongs to %v", got)
	}
	if got := unitProjects(s.m, "show-b"); len(got) != 1 || got[0] != "show-b" {
		t.Errorf("a unit in show-b belongs to %v, want [show-b]", got)
	}
	v := &api.Viewer{User: "system:serviceaccount:show-a:default", Projects: unitProjects(s.m, "show-a"),
		Unit: &api.UnitViewer{Namespace: "show-a", Job: "j", Grant: "project"}}
	for _, ns := range []string{"show-a", "show-c"} {
		if err := s.unitMay(v, ns, "workjobs", "x"); err == nil {
			t.Errorf("a unit in show-a may act in %s", ns)
		}
	}
}

// Work submitted to a Project without a namespace goes to the first
// namespace that belongs to it, never to one another Project lists too.
func TestWorkForAProjectGoesToANamespaceItOwns(t *testing.T) {
	s := farm(t)
	s.m.projects = append(s.m.projects, c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show-c"},
		Spec: c4v1.ProjectSpec{Namespaces: []string{"show-a", "show-c"}}})
	s.m.nsProject = nsOwners(s.m.projects)
	for project, want := range map[string]string{"show-c": "show-c", "show-a": "", "show-b": "show-b"} {
		if got := s.m.homeNamespace(project); got != want {
			t.Errorf("work for %s goes to %q, want %q", project, got, want)
		}
	}
}
