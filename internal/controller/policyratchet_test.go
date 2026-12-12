package controller

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A Project stored with a bad policy value before the API checked them
// keeps it through every write that leaves spec.work.policy alone (the API
// server ratchets validation: an unchanged value isn't checked against a
// new rule), and is refused when spec.work.policy changes. Until then the
// read sets the value aside for the farm's and says so (policy's
// TestAProjectValueSetAsideIsSaid). Stored under the CRD of before
// (testdata), checked under this one.
func TestAStoredBadPolicyValueMeetsTheRuleOnlyWhenPolicyChanges(t *testing.T) {
	ctx := context.Background()
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("testdata", "crd-before-policy-values")}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer env.Stop()
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	apiextv1.AddToScheme(s)
	c4v1.AddToScheme(s)
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	p := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show"}, Spec: c4v1.ProjectSpec{Namespaces: []string{"show"},
		Store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "c4d://store:7000"}}},
		Work:  &c4v1.ProjectWork{Policy: &c4v1.ProjectPolicy{Values: map[string]c4v1.PolicyValue{"escalation.pressAfter": "banana"}}}}}
	if err := c.Create(ctx, p); err != nil {
		t.Fatalf("stored under the CRD of before: %v", err)
	}

	b, err := os.ReadFile(filepath.Join("..", "..", "config", "crd", "c4.avalanche.io_projects.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(b, &crd); err != nil {
		t.Fatal(err)
	}
	var cur apiextv1.CustomResourceDefinition
	if err := c.Get(ctx, client.ObjectKey{Name: crd.Name}, &cur); err != nil {
		t.Fatal(err)
	}
	crd.ResourceVersion = cur.ResourceVersion
	if err := c.Update(ctx, &crd); err != nil {
		t.Fatal(err)
	}
	// The new schema takes effect: a fresh bad value is refused.
	deadline := time.Now().Add(30 * time.Second)
	for {
		probe := p.DeepCopy()
		probe.ObjectMeta = metav1.ObjectMeta{Name: "probe"}
		probe.Spec.Namespaces = []string{"probe"}
		if err := c.Create(ctx, probe); err != nil {
			break
		}
		c.Delete(ctx, probe)
		if time.Now().After(deadline) {
			t.Fatal("the new CRD never took effect")
		}
		time.Sleep(200 * time.Millisecond)
	}

	update := func(what string, change func(*c4v1.Project)) error {
		var got c4v1.Project
		if err := c.Get(ctx, client.ObjectKey{Name: "show"}, &got); err != nil {
			t.Fatal(err)
		}
		change(&got)
		return c.Update(ctx, &got)
	}
	if err := update("a label", func(p *c4v1.Project) { p.Labels = map[string]string{"a": "1"} }); err != nil {
		t.Errorf("a metadata write: %v", err)
	}
	if err := update("namespaces", func(p *c4v1.Project) { p.Spec.Namespaces = append(p.Spec.Namespaces, "show-2") }); err != nil {
		t.Errorf("a change elsewhere in the spec: %v", err)
	}
	err = update("policy", func(p *c4v1.Project) { p.Spec.Work.Policy.Values["asks.max"] = "2" })
	if err == nil || !strings.Contains(err.Error(), "escalation.pressAfter") {
		t.Errorf("a change to spec.work.policy: %v, want a refusal naming escalation.pressAfter", err)
	}
}
