package server

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
)

// A Project whose workloads may read only granted trees gets a farm
// tool's grant when the tool is offered, whatever its scope says: the rule
// is the one the materialization controller applies (Project.Restricted:
// scope Grants, or any grant listed). Before, the HUD granted only for
// scope Grants, so a Project with scope Store and a grant listed was left
// without the tool's grant, and its workloads' Materialization of the tool
// was refused NotGranted.
//
// Pruning an old version's grant stays for scope Grants only. Under scope
// Store a Project reads only granted trees just while it lists a grant, so
// a prune that took its last one, with nothing granted in its place (a
// spread that failed for that Project, a tool no longer offered), would
// open its whole store; adding a grant never widens anything. show-e pins
// the rule: its only grant is an old tool version's, and it keeps it.
func TestAToolIsGrantedWhereverOnlyGrantedTreesAreRead(t *testing.T) {
	s := toolFarm(t)
	ctx := context.Background()
	stores := map[string]*storeurl.Sharded{}
	for _, p := range []string{"show-a", "show-b"} {
		stores[p], _ = s.Stores(ctx, p)
	}
	stD, err := storeurl.OpenSharded([]storeurl.Spec{{Name: "s0", URL: t.TempDir()}}, storeurl.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	stores["show-d"] = stD
	s.Stores = func(_ context.Context, project string) (*storeurl.Sharded, error) { return stores[project], nil }
	grants := func(project string) []string {
		var p c4v1.Project
		if err := s.Client.Get(ctx, types.NamespacedName{Name: project}, &p); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, g := range p.Spec.Grants {
			out = append(out, g.Tree)
		}
		return out
	}

	// show-d: scope Store, one grant listed, so it reads only granted trees.
	own := putTree(t, s, "show-a", notesTool("echo own")).String()
	d := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show-d"}, Spec: c4v1.ProjectSpec{Namespaces: []string{"show-d"},
		Scope: c4v1.ScopeStore, Grants: []c4v1.Grant{{Tree: own}}}}
	if err := s.Client.Create(ctx, &d); err != nil {
		t.Fatal(err)
	}
	if !d.Restricted() {
		t.Fatal("the test's premise: show-d reads only granted trees")
	}
	s.m.projects = append(s.m.projects, d)

	_, v1 := publish(t, s, "admin", "show-a", api.ToolPublishRequest{View: putTree(t, s, "show-a", notesTool("echo hi > out.txt")).String(), Farm: true})
	finishTest(t, s, v1.Test.Job, "Succeeded", map[string]string{"out.txt": "hi"})
	s.reconcileFarmTools(ctx, s.current())
	if g := grants("show-d"); !slices.Contains(g, v1.View) || !slices.Contains(g, own) {
		t.Fatalf("show-d after v1 is offered: %v, want its own grant and v1's", g)
	}

	// show-e: scope Store, its only grant v1's.
	e := c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show-e"}, Spec: c4v1.ProjectSpec{Namespaces: []string{"show-e"},
		Scope: c4v1.ScopeStore, Grants: []c4v1.Grant{{Tree: v1.View}}}}
	if err := s.Client.Create(ctx, &e); err != nil {
		t.Fatal(err)
	}
	s.m.projects = append(s.m.projects, e)
	stores["show-e"] = stD

	// v2 is offered. Under scope Store nothing is pruned: show-d keeps v1
	// beside v2, and show-e is never left with no grant.
	_, v2 := publish(t, s, "admin", "show-a", api.ToolPublishRequest{View: putTree(t, s, "show-a", untested("echo two")).String(), Farm: true})
	for i := range s.m.projects {
		var p c4v1.Project
		s.Client.Get(ctx, types.NamespacedName{Name: s.m.projects[i].Name}, &p)
		s.m.projects[i].Spec.Grants = p.Spec.Grants
	}
	s.reconcileFarmTools(ctx, s.current())
	if g := grants("show-d"); !slices.Contains(g, v1.View) || !slices.Contains(g, v2.View) || !slices.Contains(g, own) {
		t.Errorf("show-d after v2 is offered: %v, want its own grant, v1's and v2's", g)
	}
	var got c4v1.Project
	if err := s.Client.Get(ctx, types.NamespacedName{Name: "show-e"}, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Restricted() || !slices.Contains(grants("show-e"), v1.View) {
		t.Errorf("show-e after v2 is offered: grants %v, reads only granted trees %v: a prune opened its store", grants("show-e"), got.Restricted())
	}
}
