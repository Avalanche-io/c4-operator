package controller

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A Project that says Shared and names no sharing group is refused where it
// is written, with the field it lacks. Before, it was accepted and silently
// behaved as Strict (Project.Partition), and only the Project's own Ready
// condition said so.
func TestASharedProjectNamesItsGroup(t *testing.T) {
	ctx := context.Background()
	name := "shared-" + unique()
	p := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: c4v1.ProjectSpec{
		Namespaces: []string{name}, Isolation: c4v1.IsolationShared,
		Store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "c4d://store:7000"}}}}}
	err := k8s.Create(ctx, p)
	if err == nil || !strings.Contains(err.Error(), "sharingGroup") {
		k8s.Delete(ctx, p)
		t.Fatalf("a Shared project with no sharingGroup: %v, want a refusal naming sharingGroup", err)
	}
	p.Spec.SharingGroup = "dept"
	if err := k8s.Create(ctx, p); err != nil {
		t.Fatalf("with its group: %v", err)
	}
	t.Cleanup(func() { k8s.Delete(context.Background(), p) })
	strict := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "strict-" + unique()}, Spec: c4v1.ProjectSpec{
		Namespaces: []string{name + "-s"},
		Store:      c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "c4d://store:7000"}}}}}
	if err := k8s.Create(ctx, strict); err != nil {
		t.Fatalf("a Strict project names no group: %v", err)
	}
	t.Cleanup(func() { k8s.Delete(context.Background(), strict) })
}
