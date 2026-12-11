package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A namespace belongs to at most one Project (DESIGN 6.1). One listed by
// two belongs to neither until that is fixed: its jobs are not placed,
// and the job says why, naming the namespace and both Projects. Before,
// the queue gave the namespace to whichever Project's name sorted last,
// with that Project's quotas, spend and store.
func TestANamespaceTwoProjectsListBelongsToNeither(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 4)
	ctx := context.Background()
	a := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "a-" + ns}, Spec: c4v1.ProjectSpec{Namespaces: []string{ns},
		Store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "file:///tmp/a"}}}}}
	b := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "b-" + ns}, Spec: c4v1.ProjectSpec{Namespaces: []string{ns},
		Store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "file:///tmp/b"}}}}}
	for _, p := range []*c4v1.Project{a, b} {
		if err := k8s.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		p := p
		t.Cleanup(func() { k8s.Delete(ctx, p) })
	}
	j := job(ns, "two", "render", "cpu-"+ns, map[string]string{"frames": "1-2", "estimateSeconds": "60"}, now.Add(time.Hour))
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	tick(t, q)
	if pods := unitPods(t, ns, "two"); len(pods) != 0 {
		t.Fatalf("%d unit pods placed in a namespace two Projects list", len(pods))
	}
	got := get(t, ns, "two")
	if m := q.jobs[got.UID]; m != nil && m.last != nil && (m.last.project == a.Name || m.last.project == b.Name) {
		t.Errorf("the job was given to project %s", m.last.project)
	}
	c := meta.FindStatusCondition(got.Status.Conditions, c4v1.ConditionNeedsPerson)
	if c == nil || c.Reason != c4v1.NeedsStuck || !strings.Contains(c.Message, ns) || !strings.Contains(c.Message, a.Name) || !strings.Contains(c.Message, b.Name) {
		t.Fatalf("the job doesn't say why: %+v", c)
	}
}

// Units already running when a second Project lists their namespace are
// not stopped; nothing more of the job is placed, and its status says why.
func TestUnitsRunningWhenANamespaceIsListedTwiceFinish(t *testing.T) {
	ns, q, now := farm(t, "cpu", 1, 4)
	ctx := context.Background()
	a := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "a-" + ns}, Spec: c4v1.ProjectSpec{Namespaces: []string{ns},
		Store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "file:///tmp/a"}}}}}
	if err := k8s.Create(ctx, a); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { k8s.Delete(ctx, a) })
	j := job(ns, "long", "render", "cpu-"+ns, map[string]string{"frames": "1-6", "estimateSeconds": "600"}, now.Add(3*time.Hour))
	if err := k8s.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	running := unitPods(t, ns, "long")
	if len(running) == 0 {
		t.Fatal("nothing ran before the conflict")
	}
	b := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "b-" + ns}, Spec: c4v1.ProjectSpec{Namespaces: []string{ns},
		Store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "file:///tmp/b"}}}}}
	if err := k8s.Create(ctx, b); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { k8s.Delete(ctx, b) })
	*now = now.Add(time.Minute)
	tick(t, q)
	if still := unitPods(t, ns, "long"); len(still) != len(running) {
		t.Fatalf("the conflict changed the running units: %d before, %d after", len(running), len(still))
	}
	if p := q.jobs[get(t, ns, "long").UID].last.project; p != "" {
		t.Errorf("the job is project %q's while its namespace belongs to none", p)
	}
	// One finishes: it is recorded, and nothing takes its place.
	*now = now.Add(10 * time.Minute)
	finish(t, &running[0], corev1.PodSucceeded, *now, 9*time.Minute, nil)
	tick(t, q)
	*now = now.Add(statusEvery)
	tick(t, q)
	got := get(t, ns, "long")
	if n := len(unitPods(t, ns, "long")); n != len(running)-1 || got.Status.UnitStates["succeeded"] == "" {
		t.Fatalf("after one unit finished: %d unit pods (want %d), states %v", n, len(running)-1, got.Status.UnitStates)
	}
	c := meta.FindStatusCondition(got.Status.Conditions, c4v1.ConditionNeedsPerson)
	if c == nil || c.Reason != c4v1.NeedsStuck || !strings.Contains(c.Message, b.Name) {
		t.Fatalf("the job doesn't say why: %+v", c)
	}
}
