package controller

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/Avalanche-io/c4"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// storedBefore stores p under the Project CRD kept in testdata/dir (the
// one before a rule was added), then installs this repository's Project
// CRD and waits until a fresh copy of p is refused, so the new rule is in
// force. It returns a client to that API server.
func storedBefore(t *testing.T, dir string, p *c4v1.Project) client.Client {
	t.Helper()
	ctx := context.Background()
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("testdata", dir)}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { env.Stop() })
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	apiextv1.AddToScheme(s)
	c4v1.AddToScheme(s)
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, p); err != nil {
		t.Fatalf("stored under the CRD of before: %v", err)
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "config", "crd", "c4.avalanche.io_projects.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var crd, cur apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(b, &crd); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKey{Name: crd.Name}, &cur); err != nil {
		t.Fatal(err)
	}
	crd.ResourceVersion = cur.ResourceVersion
	if err := c.Update(ctx, &crd); err != nil {
		t.Fatal(err)
	}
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
	return c
}

// The HUD grants a farm tool by appending to a Project's spec.grants, as
// editGrants does (a merge patch under an optimistic lock). A Project
// stored before a rule on its whole spec, and breaking it, is refused that
// grant by the API server: the rule is ratcheted, so a label still writes,
// but any change to the spec meets the rule. This is the refusal the HUD's
// spread now goes on past and says (TestOneRefusingProjectDoesNotStopAToolReachingTheRest).
// Measured for both rules: a Shared Project with no sharingGroup, and a
// typed spec.work.escalation.
func TestAStoredProjectANewRuleBreaksIsRefusedAToolGrant(t *testing.T) {
	store := c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "c4d://store:7000"}}}
	for _, tc := range []struct {
		rule, dir, says string
		p               *c4v1.Project
		// grantPasses: the rule sits on spec.work, not the whole spec, so
		// a change elsewhere in the spec (the HUD's grant) never meets it;
		// a change to spec.work still does.
		grantPasses bool
	}{
		{"a Shared project names a sharingGroup", "crd-before-shared-group", "Shared isolation needs a", &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show"},
			Spec: c4v1.ProjectSpec{Namespaces: []string{"show"}, Store: store, Isolation: c4v1.IsolationShared, Scope: c4v1.ScopeGrants}}, false},
		{"spec.work.escalation is refused", "crd-before-typed-escalation", "spec.work.escalation is", &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: "show"},
			Spec: c4v1.ProjectSpec{Namespaces: []string{"show"}, Store: store, Scope: c4v1.ScopeGrants,
				Work: &c4v1.ProjectWork{Escalation: &c4v1.ProjectEscalation{PressAfter: &metav1.Duration{Duration: time.Hour}}}}}, true},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			ctx := context.Background()
			c := storedBefore(t, tc.dir, tc.p)
			var cur c4v1.Project
			if err := c.Get(ctx, client.ObjectKey{Name: "show"}, &cur); err != nil {
				t.Fatal(err)
			}
			label := client.MergeFrom(cur.DeepCopy())
			cur.Labels = map[string]string{"a": "1"}
			if err := c.Patch(ctx, &cur, label); err != nil {
				t.Fatalf("a metadata write (the rule is ratcheted): %v", err)
			}
			if err := c.Get(ctx, client.ObjectKey{Name: "show"}, &cur); err != nil {
				t.Fatal(err)
			}
			grant := client.MergeFromWithOptions(cur.DeepCopy(), client.MergeFromWithOptimisticLock{})
			cur.Spec.Grants = append(cur.Spec.Grants, c4v1.Grant{Tree: c4.Identify(strings.NewReader("a farm tool")).String()})
			err := c.Patch(ctx, &cur, grant)
			t.Logf("the grant append: %v", err)
			if tc.grantPasses {
				if err != nil {
					t.Fatalf("a tool grant to a stored Project whose %q sits on spec.work: %v, want it written", tc.rule, err)
				}
				if err := c.Get(ctx, client.ObjectKey{Name: "show"}, &cur); err != nil {
					t.Fatal(err)
				}
				work := client.MergeFrom(cur.DeepCopy())
				cur.Spec.Work.Policy = &c4v1.ProjectPolicy{Values: map[string]c4v1.PolicyValue{"asks.max": "2"}}
				err := c.Patch(ctx, &cur, work)
				t.Logf("a change to spec.work: %v", err)
				if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("a change to spec.work of a stored Project that breaks %q: %v, want Invalid naming it", tc.rule, err)
				}
				return
			}
			if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), tc.says) || strings.Contains(err.Error(), "grants[") {
				t.Fatalf("a tool grant to a stored Project that breaks %q: %v, want Invalid naming that rule alone", tc.rule, err)
			}
		})
	}
}
