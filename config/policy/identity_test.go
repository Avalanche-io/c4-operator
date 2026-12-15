package policy_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// Every manifest that names the manager names exactly the one identity the
// manager checks itself against at start (c4v1.ManagerIdentity): each
// admission policy that trusts it, the Deployment's service account, and
// the RBAC bindings. Ten policies and one constant can't drift apart.
func TestEveryManifestNamesTheOneManagerIdentity(t *testing.T) {
	anyManager := regexp.MustCompile(`system:serviceaccount:[^:'"\s]+:c4-manager`)
	policies, err := filepath.Glob("*.yaml")
	if err != nil || len(policies) == 0 {
		t.Fatalf("no policies: %v", err)
	}
	naming := 0
	for _, p := range policies {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		found := anyManager.FindAllString(string(b), -1)
		if len(found) > 0 {
			naming++
		}
		for _, f := range found {
			if f != c4v1.ManagerIdentity {
				t.Errorf("%s trusts %q, and the manager is %q", p, f, c4v1.ManagerIdentity)
			}
		}
	}
	if naming < 10 {
		t.Errorf("%d policies name the manager; ten did when this test was written: a policy that trusts it by another spelling would escape this test", naming)
	}
	dep, err := os.ReadFile("../manager/manager.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dep), "serviceAccountName: "+c4v1.ManagerServiceAccount+"\n") {
		t.Errorf("the manager's Deployment doesn't run as service account %s", c4v1.ManagerServiceAccount)
	}
	rbac, err := os.ReadFile("../rbac/rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// The start check's review is the manager's own grant, not a default
	// binding a hardened cluster may have removed.
	role := string(rbac)
	if i := strings.Index(role, "kind: ClusterRole\nmetadata:\n  name: c4-manager\n"); i < 0 {
		t.Error("no ClusterRole c4-manager in the RBAC")
	} else if end := strings.Index(role[i:], "\n---"); !strings.Contains(role[i:i+max(end, 0)], "- apiGroups: [authentication.k8s.io]\n  resources: [selfsubjectreviews]\n  verbs: [create]\n") {
		t.Error("the manager's ClusterRole doesn't grant it the SelfSubjectReview its start check makes")
	}
	for _, sub := range regexp.MustCompile(`\{kind: ServiceAccount, name: c4-manager, namespace: ([^}\s]+)\}`).FindAllStringSubmatch(string(rbac), -1) {
		if sub[1] != c4v1.ManagerNamespace {
			t.Errorf("the RBAC binds c4-manager in namespace %s, and the manager is in %s", sub[1], c4v1.ManagerNamespace)
		}
	}
}
