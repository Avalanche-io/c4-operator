// Package policy_test checks the admission policies in this directory
// against a real API server (envtest): what the node daemon may write to
// pods, and that a WorkJob's owner never changes.
package policy_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coordv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

const nodeSA = "system:serviceaccount:c4-system:c4-node"

// The package's one API server (envtest), started by TestMain with the
// CRDs and every policy installed, and shared by the tests. Each test
// works in names of its own (unique), so the tests are independent of
// each other and of earlier runs (-count). A policy and its binding take a
// moment to reach the admission plugin, so tests still wait with enforced
// before a case that needs one in force.
var (
	envCfg    *rest.Config
	envClient client.Client
	envSkip   string
)

func TestMain(m *testing.M) { os.Exit(run(m)) }

func run(m *testing.M) int {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		matches, _ := filepath.Glob("../../bin/k8s/k8s/*")
		if len(matches) == 0 {
			// the tests that need no server still run
			envSkip = "envtest binaries not found; run `make envtest`"
			return m.Run()
		}
		abs, _ := filepath.Abs(matches[len(matches)-1])
		os.Setenv("KUBEBUILDER_ASSETS", abs)
	}
	env := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("..", "crd")}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintln(os.Stderr, "envtest:", err)
		return 1
	}
	defer env.Stop()
	if err := install(cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

// install makes the namespace a real cluster has for node leases and
// creates every policy file (or those in $POLICY_FILES).
func install(cfg *rest.Config) error {
	ctx := context.Background()
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	c4v1.AddToScheme(s)
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		return err
	}
	// (the API server may have made it already)
	if err := c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-node-lease"}}); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	files := []string{"node-writes.yaml", "workjob-owner.yaml", "workjob-controls.yaml", "host-runner.yaml", "lease-mounts.yaml", "submit-grants.yaml", "tracker-people.yaml", "tracker-sync.yaml", "host-pods.yaml", "deployment-bindings.yaml", "parties.yaml", "telemetry-setting.yaml", "reserved-tools.yaml", "../rbac/host-runner.yaml"}
	if v := os.Getenv("POLICY_FILES"); v != "" {
		files = strings.Split(v, ",")
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		r := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(string(data)), 4096)
		for {
			var u unstructured.Unstructured
			if err := r.Decode(&u.Object); err != nil {
				break
			}
			if len(u.Object) == 0 {
				continue
			}
			if err := c.Create(ctx, &u); err != nil {
				return fmt.Errorf("%s: %s %s: %w", f, u.GetKind(), u.GetName(), err)
			}
		}
	}
	envCfg, envClient = cfg, c
	return nil
}

// start returns the shared API server's config and an admin client.
func start(t *testing.T) (*rest.Config, client.Client) {
	t.Helper()
	if envSkip != "" {
		t.Skip(envSkip)
	}
	return envCfg, envClient
}

var names atomic.Int64

// unique returns a suffix no other test, or earlier run of a test, has
// had on this server: a test names its namespaces and cluster-scoped
// objects base+"-"+unique(). Names a policy depends on (c4-system, the
// manager's and node daemon's accounts, kube-node-lease, the telemetry
// setting, reserved tool names) keep their real values.
func unique() string { return fmt.Sprintf("t%d", names.Add(1)) }

// eventually retries f until it returns nil: a new policy takes a moment
// to reach the admission plugin.
func eventually(t *testing.T, what string, f func() error) {
	t.Helper()
	var err error
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if err = f(); err == nil {
			return
		}
	}
	t.Fatalf("%s: %v", what, err)
}

// enforced waits until policy refuses a write it must refuse. A policy and
// its binding take a moment to reach the admission plugin, and a case run
// before then would pass or fail only because the policy is not yet in
// force. probe makes the write, with a value or name of its own on each
// try, since rewriting an unchanged value is allowed and a second create
// of one name is refused for another reason. Only a refusal from policy
// counts, not one from RBAC still settling.
func enforced(t *testing.T, policy string, probe func(try int) error) {
	t.Helper()
	try := 0
	eventually(t, policy+" in force", func() error {
		try++
		err := probe(try)
		if err == nil {
			return errNotYet
		}
		if !strings.Contains(err.Error(), "ValidatingAdmissionPolicy '"+policy+"'") {
			return fmt.Errorf("refused, but not by the policy: %w", err)
		}
		return nil
	})
}

func TestNodeDaemonWrites(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	id := unique()
	ns := "saltmarsh-" + id
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	admin.Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "node-test-" + id},
		Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods"}, Verbs: []string{"get", "patch"}}}})
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "node-test-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "node-test-" + id},
		Subjects: []rbacv1.Subject{{Kind: "User", Name: nodeSA}}})
	pod := func(name, node string) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "u", Image: "x"}}}}
		if err := admin.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	mine, theirs := pod("u3", "w1"), pod("u4", "w2")

	nc := rest.CopyConfig(cfg)
	nc.Impersonate = rest.ImpersonationConfig{UserName: nodeSA, Extra: map[string][]string{"authentication.kubernetes.io/node-name": {"w1"}}}
	node, err := client.New(nc, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	annotate := func(p *corev1.Pod, k, v string) error {
		return node.Patch(ctx, p, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"`+k+`":"`+v+`"}}}`)))
	}
	enforced(t, "c4-node-writes", func(try int) error {
		return annotate(mine, "example.com/other", fmt.Sprint(try))
	})
	// the unit's notes the daemon relays: its questions and answers, how
	// far it read its messages, and its signed acts (relayActs)
	for _, k := range []string{c4v1.AnnotationOutputTree, c4v1.AnnotationPreflight, c4v1.AnnotationEgress,
		c4v1.AnnotationAsks, c4v1.AnnotationAnswers, c4v1.AnnotationSteerSeen, c4v1.AnnotationUnitActs} {
		if err := annotate(mine, k, "v"); err != nil {
			t.Errorf("%s on its own node's pod: %v", k, err)
		}
	}
	// the refusal names what it may write, made from the list it enforces
	if err := annotate(mine, "example.com/other", "x"); err == nil || !strings.Contains(err.Error(), "c4.avalanche.io/output-* and c4.avalanche.io/preflight") ||
		!strings.Contains(err.Error(), "c4.avalanche.io/unit-acts annotations") {
		t.Errorf("a refused write's message: %v", err)
	}
	if err := annotate(theirs, c4v1.AnnotationPreflight, "v"); err == nil {
		t.Error("the node wrote to a pod on another node")
	}
	if err := node.Patch(ctx, mine, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"labels":{"a":"b"}}}`))); err == nil {
		t.Error("the node changed a label")
	}
}

func TestWorkJobOwnerIsFixed(t *testing.T) {
	_, c := start(t)
	ctx := context.Background()
	id := unique()
	ns := "saltmarsh-" + id
	c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	j := &c4v1.WorkJob{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sm0140-light-v001",
		Annotations: map[string]string{c4v1.AnnotationOwner: "noor", c4v1.AnnotationSubmittedVia: "hud"}},
		Spec: c4v1.WorkJobSpec{Class: "render", Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "u", Image: "x"}}}}}}
	if err := c.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	enforced(t, "c4-workjob-owner", func(try int) error {
		return c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(fmt.Sprintf(`{"metadata":{"annotations":{"c4.avalanche.io/owner":"ivo%d"}}}`, try))))
	})
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/owner":null}}}`))); err == nil {
		t.Error("the owner was removed")
	}
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/grant":"c4forged"}}}`))); err != nil {
		t.Fatalf("adding a grant where there was none is a creation-time field the policy leaves to admission: %v", err)
	}
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/grant":"c4other"}}}`))); err == nil {
		t.Error("the grant a job was submitted under was changed")
	}
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/submitted-by-unit":"saltmarsh/other/0"}}}`))); err == nil {
		t.Error("a job was said, after its creation, to be a unit's")
	}
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/owner-groups":"[\"admins\"]"}}}`))); err == nil {
		t.Error("an owner's groups were added after the job was made")
	}
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/grant-tracker":"github"}}}`))); err == nil {
		t.Error("a job was put under a tracker's grant after it was made")
	}
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"nudge":{"hold":true}}}`))); err != nil {
		t.Errorf("an ordinary change was refused: %v", err)
	}
	// A job is a lead's from its creation, and only a lead's job is
	// answered by its lead.
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/lead-session":"session-1"}}}`))); err == nil {
		t.Error("a job was made a lead's after it was made")
	}
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"answers":{"by":"lead"}}}`))); err == nil || !strings.Contains(err.Error(), c4v1.NoLeadMessage) {
		t.Errorf("a job with no lead said its lead answers it: %v", err)
	}
	lj := &c4v1.WorkJob{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "session-1",
		Annotations: map[string]string{c4v1.AnnotationOwner: "noor", c4v1.AnnotationSubmittedVia: "mcp", c4v1.AnnotationLeadSession: "session-1"}},
		Spec: c4v1.WorkJobSpec{Class: "graph", Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "u", Image: "x"}}}}}}
	if err := c.Create(ctx, lj); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{`{"metadata":{"annotations":{"c4.avalanche.io/lead-session":"session-2"}}}`, `{"metadata":{"annotations":{"c4.avalanche.io/lead-session":null}}}`} {
		if err := c.Patch(ctx, lj, client.RawPatch(types.MergePatchType, []byte(p))); err == nil {
			t.Errorf("a lead's job's session was changed: %s", p)
		}
	}
	if err := c.Patch(ctx, lj, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"answers":{"by":"lead"}}}`))); err != nil {
		t.Errorf("a lead's job answered by its lead: %v", err)
	}
	// A job's review is set when it is created (DESIGN.md 10.6, The job's
	// review): added later, it
	// would not fit the plan the queue has replayed.
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"review":{"server":"person:noor"}}}`))); err == nil {
		t.Error("a review was added to a running job")
	}
	// A job is a forecast or not from its creation (DESIGN.md 10.12,
	// Forecast jobs): a real job
	// replaces a forecast; neither turns into the other.
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"forecast":{"slotHours":"4"}}}`))); err == nil {
		t.Error("a running job became a forecast")
	}
	// The tool a job runs under, and its networks, are set when it is
	// created (DESIGN.md 10.6, Tool jobs run under their tool): neither
	// added, widened nor removed later.
	if err := c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"tool":{"name":"fetch","network":["studio-api"]}}}`))); err == nil {
		t.Error("a tool was added to a running job")
	}
	tj := &c4v1.WorkJob{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sm0140-fetch-v001",
		Annotations: map[string]string{c4v1.AnnotationOwner: "noor", c4v1.AnnotationSubmittedVia: "hud"}},
		Spec: c4v1.WorkJobSpec{Class: "render", Tool: &c4v1.WorkTool{Name: "fetch"},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "u", Image: "x"}}}}}}
	if err := c.Create(ctx, tj); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{`{"spec":{"tool":{"network":["studio-api"]}}}`, `{"spec":{"tool":{"name":"wide"}}}`, `{"spec":{"tool":null}}`} {
		if err := c.Patch(ctx, tj, client.RawPatch(types.MergePatchType, []byte(p))); err == nil {
			t.Errorf("a job's tool was changed: %s", p)
		}
	}
	if err := c.Patch(ctx, tj, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"nudge":{"hold":true}}}`))); err != nil {
		t.Errorf("an ordinary change to a tool job was refused: %v", err)
	}

	// a bundle's owner is fixed the same way: its member job carries it
	b := &c4v1.AgentBundle{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "team",
		Annotations: map[string]string{c4v1.AnnotationOwner: "noor", c4v1.AnnotationSubmittedVia: "api"}},
		Spec: c4v1.AgentBundleSpec{Pools: []string{"team"}, Members: []c4v1.AgentMemberSpec{{Name: "lead"}}}}
	if err := c.Create(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := c.Patch(ctx, b, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/owner":"ivo"}}}`))); err == nil {
		t.Error("a bundle's owner was changed")
	}
	if err := c.Patch(ctx, b, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"suspend":true}}`))); err != nil {
		t.Errorf("an ordinary change to a bundle was refused: %v", err)
	}

	// and a lease's creator: its holder is checked against it
	l := &c4v1.CredentialLease{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "mine",
		Annotations: map[string]string{c4v1.AnnotationOwner: "noor"}}, Spec: c4v1.CredentialLeaseSpec{
		Account: "anthropic-max", Holder: "noor", BoundTo: c4v1.LeaseBinding{Owners: []string{"noor"}},
		Mode: c4v1.LeaseHolderTransfer, Target: c4v1.LeaseTarget{Pools: []string{"blocks"}},
		TTL: metav1.Duration{Duration: time.Hour}, RenewBefore: metav1.Duration{Duration: 10 * time.Minute}}}
	if err := c.Create(ctx, l); err != nil {
		t.Fatal(err)
	}
	if err := c.Patch(ctx, l, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/owner":"ivo"}}}`))); err == nil {
		t.Error("a lease's creator was changed")
	}
}

// The role a one-person farm's person submitted a job as is set when the
// job is made: never changed, removed, or added to a job made without one.
func TestWorkJobSubmittedAsIsFixed(t *testing.T) {
	_, c := start(t)
	ctx := context.Background()
	id := unique()
	ns := "saltmarsh-" + id
	c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	mk := func(name string, ann map[string]string) *c4v1.WorkJob {
		j := &c4v1.WorkJob{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: ann},
			Spec: c4v1.WorkJobSpec{Class: "render", Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "u", Image: "x"}}}}}}
		if err := c.Create(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	patch := func(j *c4v1.WorkJob, p string) error {
		return c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(p)))
	}
	j := mk("sm0140-light-v001", map[string]string{c4v1.AnnotationOwner: "noor", c4v1.AnnotationSubmittedVia: "hud", c4v1.AnnotationSubmittedAs: "artist"})
	enforced(t, "c4-workjob-owner", func(try int) error {
		return patch(j, fmt.Sprintf(`{"metadata":{"annotations":{"c4.avalanche.io/submitted-as":"wrangler%d"}}}`, try))
	})
	if err := patch(j, `{"metadata":{"annotations":{"c4.avalanche.io/submitted-as":null}}}`); err == nil {
		t.Error("the role a job was submitted as was removed")
	}
	if err := patch(j, `{"spec":{"nudge":{"hold":true}}}`); err != nil {
		t.Errorf("an ordinary change was refused: %v", err)
	}
	plain := mk("sm0140-light-v002", map[string]string{c4v1.AnnotationOwner: "noor", c4v1.AnnotationSubmittedVia: "hud"})
	if err := patch(plain, `{"metadata":{"annotations":{"c4.avalanche.io/submitted-as":"artist"}}}`); err == nil {
		t.Error("a job was said, after its creation, to be submitted as a role")
	}
}

// TestSubmitGrantsOnlyFromTheHUD: a person's grant to a Tracker is written
// only by the HUD (the manager's account), never directly, so a Tracker's
// author cannot forge or erase one.
func TestSubmitGrantsOnlyFromTheHUD(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	ns := "widgets-" + id
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-admin-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	s := runtime.NewScheme()
	c4v1.AddToScheme(s)
	hud, err := client.New(mc, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	grant := func(name string) *c4v1.SubmitGrant {
		return &c4v1.SubmitGrant{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: c4v1.SubmitGrantSpec{Person: "noor", Tracker: "github", Until: metav1.NewTime(time.Now().Add(time.Hour))}}
	}
	enforced(t, "c4-submit-grants", func(try int) error {
		return admin.Create(ctx, grant(fmt.Sprintf("forged-%d", try)))
	})
	// the manager's binding may still be settling
	g := grant("github-noor")
	eventually(t, "the HUD's grant", func() error { return hud.Create(ctx, g) })
	if err := admin.Patch(ctx, g, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"person":"mallory"}}`))); err == nil {
		t.Error("a grant was changed directly")
	}
	if err := admin.Delete(ctx, g); err == nil {
		t.Error("a grant was erased directly")
	}
	g.Spec.Revoked = &c4v1.GrantRevocation{By: "noor", At: metav1.Now()}
	if err := hud.Update(ctx, g); err != nil {
		t.Errorf("the HUD's revocation: %v", err)
	}
	// A grant goes with its namespace, or the namespace could never be
	// deleted: once it is terminating, its grants may be deleted.
	if err := admin.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a grant deleted with its namespace", func() error { return admin.Delete(ctx, g) })
}

type notYet struct{}

func (notYet) Error() string { return "not in force yet" }

var errNotYet error = notYet{}

// TestHostRunnerWrites checks what a host runner (service account
// c4-hosts/laptop-1) may write: its own Node, Lease and pods, nothing else.
func TestHostRunnerWrites(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	ns := "saltmarsh-" + id
	// Nodes and Leases are cluster-wide (Leases in kube-node-lease), so the
	// runner's machine and the other node have names of their own: the
	// policies take the host from the account's name, whatever it is.
	host, w1 := "laptop-"+id, "w1-"+id
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	admin.Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: w1}})
	as := func(host string) client.Client {
		hc := rest.CopyConfig(cfg)
		hc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-hosts:" + host,
			Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-hosts", "system:authenticated"}}
		c, err := client.New(hc, client.Options{Scheme: s})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	laptop := as(host)
	taint := []corev1.Taint{{Key: "c4.avalanche.io/host-runner", Value: "true", Effect: corev1.TaintEffectNoSchedule}}
	node := func(name string, taints []corev1.Taint) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"c4.avalanche.io/pool": "agent",
			"c4.avalanche.io/host": name}}, Spec: corev1.NodeSpec{Taints: taints}}
	}
	enforced(t, "c4-host-runner-nodes", func(int) error {
		err := laptop.Create(ctx, node("someone-else-"+id, taint))
		if err == nil {
			admin.Delete(ctx, node("someone-else-"+id, nil))
		}
		return err
	})
	if err := laptop.Create(ctx, node(host, nil)); err == nil {
		t.Fatal("a Node without the host-runner taint was created")
	}
	posing := node(host, taint)
	posing.Labels["c4.avalanche.io/host"] = "workstation-2"
	if err := laptop.Create(ctx, posing); err == nil || !strings.Contains(err.Error(), "its own name as its c4.avalanche.io/host label") {
		t.Fatalf("a Node under another machine's host label: %v", err)
	}
	owned := node(host, taint)
	owned.Annotations = map[string]string{c4v1.AnnotationNodeOwners: "noor"}
	if err := laptop.Create(ctx, owned); err == nil {
		t.Fatal("a runner named its own owners")
	}
	mine := node(host, taint)
	if err := laptop.Create(ctx, mine); err != nil {
		t.Fatalf("its own Node: %v", err)
	}
	patch := func(c client.Client, o client.Object, body string) error {
		return c.Patch(ctx, o, client.RawPatch(types.MergePatchType, []byte(body)))
	}
	if err := patch(laptop, mine, `{"metadata":{"annotations":{"c4.avalanche.io/node-owners":"noor"}}}`); err == nil {
		t.Error("a runner added its own owners after registering")
	}
	if err := patch(laptop, mine, `{"metadata":{"labels":{"c4.avalanche.io/slot-limit":"1"},"annotations":{"c4.avalanche.io/capacity-reason":"on battery"}}}`); err != nil {
		t.Errorf("slot-limit and capacity-reason: %v", err)
	}
	if err := patch(laptop, mine, `{"metadata":{"labels":{"c4.avalanche.io/pool":"gpu"}}}`); err == nil {
		t.Error("the runner moved its Node to another pool")
	}
	if err := patch(laptop, mine, `{"metadata":{"annotations":{"c4.avalanche.io/node-owners":"noor"}}}`); err == nil {
		t.Error("the runner named its Node's owners")
	}
	if err := patch(laptop, mine, `{"spec":{"taints":null}}`); err == nil {
		t.Error("the runner removed its taint")
	}
	status := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: host}}
	if err := laptop.Status().Patch(ctx, status, client.RawPatch(types.MergePatchType,
		[]byte(`{"status":{"conditions":[{"type":"Ready","status":"True","reason":"HostRunnerReady"}]}}`))); err != nil {
		t.Errorf("its own status: %v", err)
	}
	other := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: w1}}
	if err := laptop.Status().Patch(ctx, other, client.RawPatch(types.MergePatchType,
		[]byte(`{"status":{"conditions":[{"type":"Ready","status":"False","reason":"x"}]}}`))); err == nil {
		t.Error("the runner wrote another Node's status")
	}

	// pods: its own, bound to laptop-1, and one on w1
	pod := func(name, node string) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "m", Image: "x"}}}}
		if err := admin.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	onMe, onW1, unbound := pod("member-0", host), pod("render-3", w1), pod("member-1", "")
	// the pods policy (which also covers Leases) comes into force apart
	// from the Node one
	enforced(t, "c4-host-runner-pods", func(try int) error {
		return patch(laptop, onW1, fmt.Sprintf(`{"metadata":{"annotations":{"example.com/probe":"%d"}}}`, try))
	})
	if err := patch(laptop, onMe, `{"metadata":{"annotations":{"c4.avalanche.io/output-checkpoint":"c4abc","c4.avalanche.io/output-epoch":"3"}}}`); err != nil {
		t.Errorf("checkpoint annotations on its pod: %v", err)
	}
	// the safe point it relays, and a generator's expansion document
	if err := patch(laptop, onMe, `{"metadata":{"annotations":{"c4.avalanche.io/safepoint":"{\"seq\":1}","c4.avalanche.io/output-expand":"c4abc","c4.avalanche.io/output-verdict":"c4def","c4.avalanche.io/output-measure":"c4fed","c4.avalanche.io/output-usage":"c4bee","c4.avalanche.io/output-tree":"c4cab","c4.avalanche.io/output-provenance":"c4rec","c4.avalanche.io/output-summary":"c4sum","c4.avalanche.io/asks":"[]","c4.avalanche.io/answers":"[]","c4.avalanche.io/steer-seen":"1"}}}`); err != nil {
		t.Fatalf("the runner relays a safe point and names its documents on its pod: %v", err)
	}
	// but not the queue's answer
	// a unit's signed acts, relayed as the node daemon relays them
	if err := patch(laptop, onMe, `{"metadata":{"annotations":{"c4.avalanche.io/unit-acts":"[]"}}}`); err != nil {
		t.Errorf("unit-acts on its pod: %v", err)
	}
	if err := patch(laptop, onMe, `{"metadata":{"annotations":{"c4.avalanche.io/safepoint-decision":"{\"seq\":1,\"do\":\"continue\"}"}}}`); err == nil {
		t.Fatal("the runner wrote the queue's safe-point decision")
	}
	if err := patch(laptop, onMe, `{"metadata":{"annotations":{"c4.avalanche.io/owner":"someone"}}}`); err == nil {
		t.Error("the runner set another annotation")
	}
	if err := patch(laptop, onW1, `{"metadata":{"annotations":{"c4.avalanche.io/output-epoch":"1"}}}`); err == nil {
		t.Error("the runner wrote to a pod on another node")
	}
	if err := laptop.Status().Patch(ctx, onMe, client.RawPatch(types.MergePatchType, []byte(`{"status":{"phase":"Running"}}`))); err != nil {
		t.Errorf("its pod's status: %v", err)
	}
	if err := laptop.Status().Patch(ctx, onW1, client.RawPatch(types.MergePatchType, []byte(`{"status":{"phase":"Failed"}}`))); err == nil {
		t.Error("the runner wrote another node's pod's status")
	}
	bind := func(target string) error {
		return laptop.SubResource("binding").Create(ctx, unbound, &corev1.Binding{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: unbound.Name},
			Target:     corev1.ObjectReference{Kind: "Node", Name: target}})
	}
	if err := bind(w1); err == nil {
		t.Error("the runner bound a pod to another node")
	}
	// the queue creates host pods bound: a runner binds nothing, not even
	// to itself
	if err := bind(host); !apierrors.IsForbidden(err) {
		t.Errorf("binding to itself: %v", err)
	}

	// it finishes the deletion of its pod the farm is deleting, and
	// deletes nothing else
	zero := int64(0)
	del := func(p *corev1.Pod) error {
		return laptop.Delete(ctx, p, &client.DeleteOptions{GracePeriodSeconds: &zero})
	}
	held := func(name, node string) *corev1.Pod {
		p := pod(name, node)
		p.Finalizers = []string{"c4.avalanche.io/unit"}
		if err := admin.Update(ctx, p); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			admin.Patch(ctx, p, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`)))
		})
		return p
	}
	if err := del(onMe); err == nil {
		t.Error("the runner deleted its pod the farm is not deleting")
	}
	ownPod, otherPod := held("member-2", host), held("render-4", w1)
	for _, p := range []*corev1.Pod{ownPod, otherPod} {
		if err := admin.Delete(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// the queue's drain mark, only on a pod the farm is deleting, and no
	// other yield
	if err := patch(laptop, onMe, `{"metadata":{"annotations":{"c4.avalanche.io/yield":"disruption"}}}`); err == nil {
		t.Error("the runner marked a pod the farm is not deleting as drained")
	}
	if err := patch(laptop, ownPod, `{"metadata":{"annotations":{"c4.avalanche.io/yield":"reclaim"}}}`); err == nil {
		t.Error("the runner wrote a yield other than the drain mark")
	}
	if err := patch(laptop, ownPod, `{"metadata":{"annotations":{"c4.avalanche.io/yield":"disruption"}}}`); err != nil {
		t.Errorf("the drain mark on its pod the farm is deleting: %v", err)
	}
	if err := del(ownPod); err != nil {
		t.Errorf("finishing the deletion of its own pod: %v", err)
	}
	if err := del(otherPod); err == nil {
		t.Error("the runner deleted another node's pod")
	}

	// its Lease, and not another's
	micro := metav1.NewMicroTime(time.Now())
	lease := func(name string) *coordv1.Lease {
		return &coordv1.Lease{ObjectMeta: metav1.ObjectMeta{Namespace: "kube-node-lease", Name: name},
			Spec: coordv1.LeaseSpec{HolderIdentity: &name, RenewTime: &micro}}
	}
	ls := runtime.NewScheme()
	coordv1.AddToScheme(ls)
	hc := rest.CopyConfig(cfg)
	hc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-hosts:" + host,
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-hosts", "system:authenticated"}}
	lc, _ := client.New(hc, client.Options{Scheme: ls})
	if err := lc.Create(ctx, lease(host)); err != nil {
		t.Errorf("its own Lease: %v", err)
	}
	if err := lc.Create(ctx, lease(w1)); err == nil {
		t.Error("the runner made another node's Lease")
	}
}

// TestLeaseMounts checks who may mount a credential lease's Secret: only
// the work queue (the manager's account), as a Secret volume; nobody puts
// one in an environment variable or a projected volume.
func TestLeaseMounts(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	ns := "practice-" + id
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	// the manager's account, with the rights to create pods
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-pods-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	manager, err := client.New(mc, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	pod := func(edit func(*corev1.Pod)) *corev1.Pod {
		n++
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: fmt.Sprintf("unit-%d", n)},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "block", Image: "x"}}}}
		edit(p)
		return p
	}
	withLease := func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "lease", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "c4-lease-noor-claude"}}}}
		p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "lease", MountPath: "/etc/c4/lease", ReadOnly: true}}
	}
	enforced(t, "c4-lease-mounts", func(int) error { return admin.Create(ctx, pod(withLease)) })
	// the manager's binding may still be settling
	unit := pod(withLease)
	eventually(t, "the queue's unit pod with its lease", func() error { return manager.Create(ctx, unit) })
	// others still annotate it (the node daemon's output annotations)
	if err := admin.Patch(ctx, unit, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/output-tree":"c4abc"}}}`))); err != nil {
		t.Errorf("annotating a unit pod with a lease: %v", err)
	}
	if err := admin.Create(ctx, pod(func(*corev1.Pod) {})); err != nil {
		t.Errorf("a pod with no lease: %v", err)
	}
	env := func(p *corev1.Pod) {
		p.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "T", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "c4-lease-noor-claude"}, Key: ".credentials.json"}}}}
	}
	if err := manager.Create(ctx, pod(env)); err == nil {
		t.Error("a lease went into an environment variable")
	}
	envFrom := func(p *corev1.Pod) {
		p.Spec.Containers[0].EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "c4-lease-noor-claude"}}}}
	}
	if err := manager.Create(ctx, pod(envFrom)); err == nil {
		t.Error("a lease went into the environment")
	}
	projected := func(p *corev1.Pod) {
		p.Spec.Volumes = []corev1.Volume{{Name: "all", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			Sources: []corev1.VolumeProjection{{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "c4-lease-noor-claude"}}}}}}}}
	}
	if err := manager.Create(ctx, pod(projected)); err == nil {
		t.Error("a lease was projected")
	}
}

// Only the work queue makes a pod a WorkJob's unit: no one else creates a
// pod whose controller reference names a WorkJob, or adds one to a pod
// later, so a host runner may read a pod's owner from the job it names.
// Others still annotate unit pods, and anyone may drop the reference.
func TestOnlyTheQueueMakesUnitPods(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	ns := "agents-" + id
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-pods-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	manager, err := client.New(mc, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	ref := []metav1.OwnerReference{{APIVersion: c4v1.GroupVersion.String(), Kind: "WorkJob", Name: "team",
		UID: "6b1f0d4e-0000-4000-8000-000000000001", Controller: &yes}}
	pod := func(name string, refs []metav1.OwnerReference) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, OwnerReferences: refs},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "member", Image: "c4-agent"}}}}
	}
	enforced(t, "c4-host-pods", func(try int) error { return admin.Create(ctx, pod(fmt.Sprintf("forged-%d", try), ref)) })
	unit := pod("lead-0", ref)
	eventually(t, "the queue's unit pod", func() error { return manager.Create(ctx, unit) })
	if err := admin.Patch(ctx, unit, client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"c4.avalanche.io/output-epoch":"3"}}}`))); err != nil {
		t.Errorf("annotating a unit pod: %v", err)
	}

	plain := pod("plain", nil)
	if err := admin.Create(ctx, plain); err != nil {
		t.Fatalf("a pod of no job: %v", err)
	}
	forge := client.MergeFrom(plain.DeepCopy())
	plain.OwnerReferences = ref
	if err := admin.Patch(ctx, plain, forge); err == nil || !strings.Contains(err.Error(), "c4-host-pods") {
		t.Errorf("a WorkJob reference added to a pod later: %v", err)
	}
	orphan := client.MergeFrom(unit.DeepCopy())
	unit.OwnerReferences = nil
	if err := admin.Patch(ctx, unit, orphan); err != nil {
		t.Errorf("dropping the reference: %v", err)
	}
}

// TestControlsOnlyFromTheHUD: a job's controls (decide, supply, withdraw,
// steer, requeue and the rest) are written only by the manager's account,
// the HUD, which checks who may give each and signs it; a cluster admin
// patching one directly is refused, and other annotations are untouched.
func TestControlsOnlyFromTheHUD(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	ns := "saltmarsh-" + id
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-admin-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	s := runtime.NewScheme()
	c4v1.AddToScheme(s)
	hud, err := client.New(mc, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name string, anno map[string]string) *c4v1.WorkJob {
		return &c4v1.WorkJob{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: anno},
			Spec: c4v1.WorkJobSpec{Class: "render", Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "u", Image: "x"}}}}}}
	}
	j := mk("sm0140-light-v001", nil)
	if err := admin.Create(ctx, j); err != nil {
		t.Fatal(err)
	}
	patch := func(c client.Client, k, v string) error {
		return c.Patch(ctx, j, client.RawPatch(types.MergePatchType, []byte(fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, k, v))))
	}
	enforced(t, "c4-workjob-controls", func(try int) error {
		return patch(admin, c4v1.AnnotationDecide, fmt.Sprintf(`{"token":"t%d"}`, try))
	})
	for _, k := range []string{c4v1.AnnotationSupply, c4v1.AnnotationSteer, c4v1.AnnotationRequeue, c4v1.AnnotationAcks, c4v1.AnnotationAllowNodes, c4v1.AnnotationAcceptValidated, c4v1.AnnotationWithdrawNeeds, c4v1.AnnotationAppend, c4v1.AnnotationPlan, c4v1.AnnotationClose, c4v1.AnnotationControlRecords, "c4.avalanche.io/submission-record"} {
		if err := patch(admin, k, "x"); err == nil {
			t.Errorf("%s written directly", k)
		}
	}
	// the record of the submission that made a job: the HUD's to add, once
	if err := patch(hud, "c4.avalanche.io/submission-record", "c4first"); err != nil {
		t.Errorf("the HUD naming a job's submission record: %v", err)
	}
	if err := patch(hud, "c4.avalanche.io/submission-record", "c4other"); err == nil {
		t.Error("a job's submission record changed")
	}
	if err := patch(hud, c4v1.AnnotationDecide, `{"token":"hud"}`); err != nil {
		t.Errorf("the HUD's decide: %v", err)
	}
	if err := patch(hud, c4v1.AnnotationWithdrawNeeds, `[{"token":"hud"}]`); err != nil {
		t.Errorf("the HUD's withdrawal: %v", err)
	}
	if err := patch(admin, "example.com/note", "fine"); err != nil {
		t.Errorf("another annotation: %v", err)
	}
	if err := admin.Create(ctx, mk("sm0140-light-v002", map[string]string{c4v1.AnnotationRequeue: "t:1"})); err == nil {
		t.Error("a job created with a control by someone other than the HUD")
	}
	if err := hud.Create(ctx, mk("sm0140-light-v003", map[string]string{c4v1.AnnotationRequeue: "t:1"})); err != nil {
		t.Errorf("the HUD creating a job with a control: %v", err)
	}

	// the publish-test label hides a job's failures: only the HUD sets it
	const toolTest = "c4.avalanche.io/tool-test"
	labelled := func(name string) *c4v1.WorkJob {
		j := mk(name, nil)
		j.Labels = map[string]string{toolTest: "fetch"}
		return j
	}
	if err := admin.Create(ctx, labelled("sm0140-light-v004")); err == nil || !strings.Contains(err.Error(), "only the HUD marks a job a tool's publish test") {
		t.Errorf("an ordinary job created as a tool's test: %v", err)
	}
	if err := c4Patch(ctx, admin, j, fmt.Sprintf(`{"metadata":{"labels":{%q:"fetch"}}}`, toolTest)); err == nil {
		t.Error("a job relabelled as a tool's test")
	}
	tj := labelled("sm0140-light-v005")
	if err := hud.Create(ctx, tj); err != nil {
		t.Fatalf("the HUD making a tool's test: %v", err)
	}
	if err := c4Patch(ctx, admin, tj, fmt.Sprintf(`{"metadata":{"labels":{%q:null}}}`, toolTest)); err == nil {
		t.Error("a tool's test unlabelled by someone other than the HUD")
	}
}

func c4Patch(ctx context.Context, c client.Client, o client.Object, body string) error {
	return c.Patch(ctx, o, client.RawPatch(types.MergePatchType, []byte(body)))
}

// TestTrackerPeopleOnlyFromTheHUD: a person's confirmation that a tracker
// login is them is written only by the HUD (the manager's account), so a
// Tracker's author cannot make a login decide as anyone; it goes with its
// namespace.
func TestTrackerPeopleOnlyFromTheHUD(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	ns := "widgets-" + id
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-admin-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	s := runtime.NewScheme()
	c4v1.AddToScheme(s)
	hud, err := client.New(mc, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	entry := func(name, person string) *c4v1.TrackerPerson {
		return &c4v1.TrackerPerson{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: c4v1.TrackerPersonSpec{Tracker: "github", Login: "dana", Person: person,
				Offer:    c4v1.TrackerPersonOffer{From: "spec.people", Generation: 1},
				Accepted: c4v1.TrackerPersonAct{By: person, At: metav1.Now()}}}
	}
	enforced(t, "c4-tracker-people", func(try int) error {
		return admin.Create(ctx, entry(fmt.Sprintf("forged-%d", try), "dana"))
	})
	e := entry("github-dana", "dana")
	eventually(t, "the HUD's entry", func() error { return hud.Create(ctx, e) })
	if err := admin.Patch(ctx, e, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"person":"mallory"}}`))); err == nil {
		t.Error("an entry was changed directly")
	}
	if err := admin.Delete(ctx, e); err == nil {
		t.Error("an entry was erased directly")
	}
	if err := admin.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "an entry deleted with its namespace", func() error { return admin.Delete(ctx, e) })
}

// Only the HUD (the manager's account) binds a farm to its owner: an
// admin cannot create, change or delete a binding directly, and the
// manager itself cannot change one, since a new owner is a new binding.
func TestBindingsOnlyFromTheHUD(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-admin-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	s := runtime.NewScheme()
	c4v1.AddToScheme(s)
	hud, err := client.New(mc, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name, owner string) *c4v1.DeploymentBinding {
		return &c4v1.DeploymentBinding{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: c4v1.DeploymentBindingSpec{
			Owner: owner, To: "laptop-1/*", For: []string{"task/v1"}, Start: metav1.Now(), By: "noor"}}
	}
	enforced(t, "c4-deployment-bindings", func(try int) error {
		return admin.Create(ctx, mk(fmt.Sprintf("probe-%s-%d", id, try), "mallory"))
	})
	b := mk(c4v1.FarmBindingName, "noor")
	// The farm binding keeps its real name, of which there is one per farm,
	// so it goes when the test ends (only the HUD may delete it), and a
	// later run (-count) binds the farm again.
	t.Cleanup(func() {
		if err := hud.Delete(ctx, mk(c4v1.FarmBindingName, "")); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("removing the farm binding: %v", err)
		}
	})
	if err := hud.Create(ctx, b); err != nil {
		t.Fatalf("the HUD binds the farm: %v", err)
	}
	changed := b.DeepCopy()
	changed.Spec.Owner = "mallory"
	if err := admin.Update(ctx, changed); err == nil {
		t.Error("an admin changed the farm's owner")
	}
	if err := hud.Update(ctx, changed); err == nil || !strings.Contains(err.Error(), "a new owner is a new binding") {
		t.Errorf("the HUD changed a binding in place: %v", err)
	}
	// Nor does a binding become one person's later: onePerson is the
	// installer's word at bind time, like the owner.
	solo := b.DeepCopy()
	solo.Spec.OnePerson = true
	if err := admin.Update(ctx, solo); err == nil {
		t.Error("an admin made a shared farm one person's")
	}
	if err := hud.Update(ctx, solo); err == nil || !strings.Contains(err.Error(), "a new owner is a new binding") {
		t.Errorf("the HUD made a binding one person's in place: %v", err)
	}
	if err := admin.Delete(ctx, b); err == nil {
		t.Error("an admin deleted the farm binding")
	}

	// A binding for one deployment names exactly one; its spec never
	// changes, and its early end is set once, never changed or taken back.
	for i, to := range []string{"laptop-1/node", "laptop-1/node/", "laptop-1/sa/show-a/x", "laptop-1/component/issuer", "laptop-1/node/Laptop"} {
		bad := mk(fmt.Sprintf("bad-%s-%d", id, i), "noor")
		bad.Spec.To = to
		if err := hud.Create(ctx, bad); err == nil {
			t.Errorf("a binding to %q", to)
		}
	}
	node := mk("node-laptop-1-"+id, "noor")
	node.Spec.To = "laptop-1/node/laptop-1"
	if err := hud.Create(ctx, node); err != nil {
		t.Fatalf("the HUD binds a node: %v", err)
	}
	node.Ended = &c4v1.DeploymentBindingEnd{At: metav1.Now(), By: "noor", Record: "c4end"}
	if err := hud.Update(ctx, node); err != nil {
		t.Fatalf("the HUD ends a binding: %v", err)
	}
	again := node.DeepCopy()
	again.Ended.Record = "c4other"
	if err := hud.Update(ctx, again); err == nil || !strings.Contains(err.Error(), "a binding's end never changes") {
		t.Errorf("the HUD changed a binding's end: %v", err)
	}
	back := node.DeepCopy()
	back.Ended = nil
	if err := hud.Update(ctx, back); err == nil || !strings.Contains(err.Error(), "never taken back") {
		t.Errorf("the HUD took a binding's end back: %v", err)
	}
}

// Only the HUD (the manager's account) makes and changes a Party: an
// admin cannot make one, change one or delete one, and nobody deletes
// one, the manager included, so a party's name is never reused. A
// party's kind never changes, and only a person has sign-ins.
func TestPartiesOnlyFromTheHUD(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-admin-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	s := runtime.NewScheme()
	c4v1.AddToScheme(s)
	hud, err := client.New(mc, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	mk := func(name, kind string) *c4v1.Party {
		return &c4v1.Party{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: c4v1.PartySpec{Kind: kind, DisplayName: "Kestrel Productions",
			Made: c4v1.PartyAct{By: "ines", At: metav1.NewTime(time.Now().Truncate(time.Second))}}}
	}
	enforced(t, "c4-parties", func(try int) error {
		return admin.Create(ctx, mk(fmt.Sprintf("probe-%s-%d", id, try), c4v1.PartyOrganisation))
	})
	p := mk("kestrel-"+id, c4v1.PartyOrganisation)
	if err := hud.Create(ctx, p); err != nil {
		t.Fatalf("the HUD makes a party: %v", err)
	}
	renamed := p.DeepCopy()
	renamed.Spec.DisplayName = "Mallory Films"
	if err := admin.Update(ctx, renamed); err == nil {
		t.Error("an admin changed a party")
	}
	if err := hud.Update(ctx, renamed); err != nil {
		t.Errorf("the HUD changes a party's display name: %v", err)
	}
	if err := hud.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
		t.Fatal(err)
	}
	person := p.DeepCopy()
	person.Spec.Kind = c4v1.PartyPerson
	if err := hud.Update(ctx, person); err == nil || !strings.Contains(err.Error(), "a party's kind never changes") {
		t.Errorf("the HUD changed a party's kind: %v", err)
	}
	signIns := p.DeepCopy()
	signIns.Spec.SignIns = []c4v1.PartySignIn{{Subject: "mallory"}}
	if err := hud.Update(ctx, signIns); err == nil || !strings.Contains(err.Error(), "only a person has sign-ins") {
		t.Errorf("an organisation got sign-ins: %v", err)
	}
	for who, c := range map[string]client.Client{"an admin": admin, "the HUD": hud} {
		if err := c.Delete(ctx, p); err == nil || !strings.Contains(err.Error(), "never deleted") {
			t.Errorf("%s deleted a party: %v", who, err)
		}
	}
}

// The farm's telemetry setting is the manager's alone to write: an admin
// with ConfigMap access in c4-system cannot raise the tier around the
// HUD's custody rule, nor delete the setting; other ConfigMaps there are
// untouched by the policy.
func TestTelemetrySettingOnlyFromTheManager(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "c4-system"}})
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-admin-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	manager, err := client.New(mc, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	// The policy matches the setting by its real name in c4-system, so it
	// keeps both; the manager's create below first removes one an earlier
	// run (-count) left.
	setting := func(tier string) *corev1.ConfigMap {
		return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "c4-system", Name: "c4-telemetry-setting"}, Data: map[string]string{"tier": tier}}
	}
	enforced(t, "c4-telemetry-setting", func(try int) error {
		cm := setting(fmt.Sprint("b", try))
		err := admin.Create(ctx, cm)
		if err == nil {
			// made before the policy was in force: take it away again, as
			// the manager, whom the policy lets delete it once it is
			manager.Delete(ctx, cm)
		}
		return err
	})
	cm := setting("a")
	eventually(t, "the manager's setting", func() error {
		// a probe the policy came into force under, or an earlier run's
		// setting, may still be there
		if err := manager.Delete(ctx, setting("")); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		return manager.Create(ctx, cm)
	})
	if err := admin.Patch(ctx, cm, client.RawPatch(types.MergePatchType, []byte(`{"data":{"tier":"b"}}`))); err == nil {
		t.Error("the tier was raised directly")
	}
	if err := admin.Delete(ctx, cm); err == nil {
		t.Error("the setting was deleted directly")
	}
	if err := manager.Patch(ctx, cm, client.RawPatch(types.MergePatchType, []byte(`{"data":{"tier":"b"}}`))); err != nil {
		t.Errorf("the manager could not change the tier: %v", err)
	}
	other := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "c4-system", Name: "c4-other-" + id}, Data: map[string]string{"x": "y"}}
	if err := admin.Create(ctx, other); err != nil {
		t.Errorf("another ConfigMap was refused: %v", err)
	}
}

// TestReservedToolNames: only the manager makes a Tool with a farm tool's
// name, in any namespace, so no project can stand one in for the farm's.
func TestReservedToolNames(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	ns := "saltmarsh-" + id
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "c4-system"}})
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-admin-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	mc := rest.CopyConfig(cfg)
	mc.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:c4-system:c4-manager",
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:c4-system", "system:authenticated"}}
	s := runtime.NewScheme()
	c4v1.AddToScheme(s)
	manager, err := client.New(mc, client.Options{Scheme: s})
	if err != nil {
		t.Fatal(err)
	}
	tool := func(ns, name string) *c4v1.Tool {
		return &c4v1.Tool{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	}
	enforced(t, "c4-reserved-tools", func(try int) error {
		return admin.Create(ctx, tool(ns, c4v1.NoneTool))
	})
	for _, name := range c4v1.FarmTools {
		for _, in := range []string{ns, "c4-system"} {
			err := admin.Create(ctx, tool(in, name))
			if err == nil || !strings.Contains(err.Error(), name+" is one of the farm's own tools") {
				t.Errorf("%s/%s by an admin: %v", in, name, err)
			}
		}
	}
	if err := admin.Create(ctx, tool(ns, "render")); err != nil {
		t.Errorf("another name: %v", err)
	}
	// The farm's none keeps its real name in its real namespace, so it
	// goes when the test ends (the policy holds creates and updates, not
	// deletes), and a later run (-count) makes it again.
	t.Cleanup(func() {
		if err := admin.Delete(ctx, tool("c4-system", c4v1.NoneTool)); err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("removing the farm's none: %v", err)
		}
	})
	if err := manager.Create(ctx, tool("c4-system", c4v1.NoneTool)); err != nil {
		t.Errorf("the manager's none: %v", err)
	}
	none := tool("c4-system", c4v1.NoneTool)
	if err := admin.Get(ctx, client.ObjectKeyFromObject(none), none); err != nil {
		t.Fatal(err)
	}
	none.Spec.Egress = []c4v1.ToolEgress{{CIDR: "0.0.0.0/0"}}
	if err := admin.Update(ctx, none); err == nil {
		t.Error("an admin opened the farm's none")
	}
}

// The policy's reserved names are the farm's tools (c4v1.FarmTools).
func TestReservedToolNamesMatchTheFarm(t *testing.T) {
	data, err := os.ReadFile("reserved-tools.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := "['" + strings.Join(c4v1.FarmTools, "', '") + "']"
	if !strings.Contains(string(data), `expression: "`+want+`"`) {
		t.Fatalf("reserved-tools.yaml does not reserve %s", want)
	}
}

// A Tracker's sync is named only at install or by the manager: it hands
// that account a relay's signing certificate. A project editor who may
// change a Tracker cannot set, change or clear it, and its account is in
// the Tracker's namespace or c4-system, whoever names it.
func TestTrackerSyncOnlyAtInstall(t *testing.T) {
	cfg, admin := start(t)
	ctx := context.Background()
	id := unique()
	ns := "widgets-" + id
	admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	admin.Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "tracker-editor-" + id},
		Rules: []rbacv1.PolicyRule{{APIGroups: []string{"c4.avalanche.io"}, Resources: []string{"trackers"}, Verbs: []string{"get", "create", "update", "patch"}}}})
	admin.Create(ctx, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "lee-trackers"},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "tracker-editor-" + id},
		Subjects: []rbacv1.Subject{{Kind: "User", Name: "lee"}}})
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "manager-admin-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "c4-manager", Namespace: "c4-system"}}})
	as := func(user string, groups ...string) client.Client {
		c := rest.CopyConfig(cfg)
		c.Impersonate = rest.ImpersonationConfig{UserName: user, Groups: append(groups, "system:authenticated")}
		s := runtime.NewScheme()
		c4v1.AddToScheme(s)
		cl, err := client.New(c, client.Options{Scheme: s})
		if err != nil {
			t.Fatal(err)
		}
		return cl
	}
	lee := as("lee")
	manager := as("system:serviceaccount:c4-system:c4-manager", "system:serviceaccounts", "system:serviceaccounts:c4-system")
	sync := &c4v1.TrackerSync{Namespace: "c4-system", ServiceAccount: "c4-sync"}
	tracker := func(name string, s *c4v1.TrackerSync) *c4v1.Tracker {
		return &c4v1.Tracker{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec: c4v1.TrackerSpec{Kind: "github", Endpoint: "https://api.github.example", Credential: c4v1.TrackerCredential{Secret: c4v1.TrackerSecretKey{Name: "gh", Key: "token"}}, Sync: s}}
	}
	enforced(t, "c4-tracker-sync", func(try int) error {
		return lee.Create(ctx, tracker(fmt.Sprintf("probe-%d", try), sync))
	})
	plain := tracker("github", nil)
	if err := lee.Create(ctx, plain); err != nil {
		t.Fatalf("a project editor makes a Tracker with no sync: %v", err)
	}
	if err := lee.Patch(ctx, plain, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"people":{"dana":"dana"}}}`))); err != nil {
		t.Errorf("a project editor changes the people map: %v", err)
	}
	if err := lee.Patch(ctx, plain, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"sync":{"namespace":"`+ns+`","serviceAccount":"mine"}}}`))); err == nil {
		t.Error("a project editor named a sync")
	}
	installed := tracker("flow", sync)
	if err := admin.Create(ctx, installed); err != nil {
		t.Fatalf("a cluster admin names the sync at install: %v", err)
	}
	if err := lee.Patch(ctx, installed, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"sync":{"namespace":"`+ns+`","serviceAccount":"mine"}}}`))); err == nil {
		t.Error("a project editor changed the sync")
	}
	if err := lee.Patch(ctx, installed, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"sync":null}}`))); err == nil {
		t.Error("a project editor cleared the sync")
	}
	if err := lee.Patch(ctx, installed, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"people":{"dana":"dana"}}}`))); err != nil {
		t.Errorf("a project editor changes the rest of a Tracker with a sync: %v", err)
	}
	// a cluster admin by a binding, not system:masters (kind's and
	// kubeadm's admin, kubeadm:cluster-admins)
	admin.Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "kubeadm-admins-" + id},
		RoleRef:  rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects: []rbacv1.Subject{{Kind: "Group", Name: "kubeadm:cluster-admins"}}})
	installer := as("kubernetes-admin", "kubeadm:cluster-admins")
	eventually(t, "an installer bound to cluster-admin names a sync", func() error {
		return installer.Create(ctx, tracker("mlflow", sync))
	})
	if err := manager.Create(ctx, tracker("kitsu", &c4v1.TrackerSync{Namespace: ns, ServiceAccount: "kitsu-sync"})); err != nil {
		t.Errorf("the manager names a sync in the Tracker's namespace: %v", err)
	}
	if err := admin.Create(ctx, tracker("linear", &c4v1.TrackerSync{Namespace: "show-b", ServiceAccount: "c4-sync"})); err == nil ||
		!strings.Contains(err.Error(), "own namespace or the farm") {
		t.Errorf("a sync in another project's namespace: %v", err)
	}
}
