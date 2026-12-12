package server

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
)

// A control on a cluster-scoped object leaves its Event in default, the
// one namespace the API server takes an Event about such an object in; a
// control on a namespaced object leaves it in that object's namespace.
// Before, the HUD put a cluster-scoped object's Event in its own
// namespace, the API server refused it ("involvedObject.namespace … does
// not match event.namespace"), the HUD logged the refusal, and the book's
// view of a Node or a CapacityRequest never showed the control. Measured
// against a real API server: a fake client would take the Event. The book
// reads these kinds in default already, and finds them there.
func TestAControlOnAClusterScopedObjectLeavesItsEvent(t *testing.T) {
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("..", "..", "..", "config", "crd")}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer env.Stop()
	kube := kubernetes.NewForConfigOrDie(cfg)
	ctx := context.Background()
	for _, ns := range []string{"c4-system", "show-a"} {
		if _, err := kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	var logs bytes.Buffer
	s := &Server{Kube: kube, Namespace: "c4-system", Loc: time.UTC, Log: zap.New(zap.WriteTo(&logs))}
	controls := []struct {
		kind string
		obj  client.Object
	}{
		{"Node", &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", UID: "u-node"}}},
		{"Party", &c4v1.Party{ObjectMeta: metav1.ObjectMeta{Name: "kestrel", UID: "u-party"}}},
		{"DeploymentBinding", &c4v1.DeploymentBinding{ObjectMeta: metav1.ObjectMeta{Name: "farm", UID: "u-binding"}}},
		{"CapacityRequest", &c4v1.CapacityRequest{ObjectMeta: metav1.ObjectMeta{Name: "cr-1", UID: "u-cr"}}},
		{"WorkJob", &c4v1.WorkJob{ObjectMeta: metav1.ObjectMeta{Name: "sh010", Namespace: "show-a", UID: "u-job"}}},
	}
	for _, c := range controls {
		s.record(ctx, c.obj, c.kind, "dana", "Changed", c.kind+" changed", bookNote{})
	}
	for _, c := range controls {
		ns := c.obj.GetNamespace()
		if ns == "" {
			ns = metav1.NamespaceDefault
		}
		l, err := kube.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.kind=" + c.kind})
		if err != nil {
			t.Fatal(err)
		}
		if len(l.Items) != 1 || l.Items[0].InvolvedObject.Name != c.obj.GetName() {
			t.Fatalf("a control on a %s left %d Events in %s; the HUD's log:\n%s", c.kind, len(l.Items), ns, logs.String())
		}
	}
	// The book's view finds them where they are.
	m := &model{byKey: map[string]*jobRec{}, nsProject: map[string]string{},
		crs: []c4v1.CapacityRequest{{ObjectMeta: metav1.ObjectMeta{Name: "cr-1"}, Spec: c4v1.CapacityRequestSpec{Pool: "gpu", Slots: 2}}}}
	b := s.book(ctx, m, &api.Viewer{User: "ops", Role: "farm-admin", All: true}, nil, 100)
	seen := map[string]bool{}
	for _, e := range b.Entries {
		seen[e.Object.Type] = true
	}
	if !seen["node"] || !seen["capacity"] {
		t.Fatalf("the book shows %v, want the node's and the capacity request's controls", seen)
	}
}
