package controller

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/project"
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

// Each problem the Project's Ready condition used to list is seen where it
// is met: on the Materialization that needs the Project, its store or its
// grant, as its phase Failed with a reason and the problem in its message. The test's own
// API server runs no reconciler, so the status read is the one this
// reconcile wrote.
func TestAProjectsProblemIsSeenWhereItIsMet(t *testing.T) {
	ctx := context.Background()
	pm := pinMoveEnv(t)
	cached := pm.cached(t)
	st := newStore(t)
	v := st.ingest(t, map[string]string{"a/frame.exr": "bytes"})
	for _, c := range []struct {
		name      string
		store     c4v1.ProjectStore
		scope     c4v1.Scope
		grants    []c4v1.Grant
		refuse    bool // the registry refuses local shards, as every farm command's does
		reason    string
		inMessage string
	}{
		{name: "local", store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: st.dir}}}, refuse: true,
			reason: "StoreUnavailable", inMessage: "local path"},
		{name: "secret", store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: st.dir}},
			CredentialsSecretRef: &corev1.LocalObjectReference{Name: "absent"}},
			reason: "StoreUnavailable", inMessage: "absent"},
		{name: "userinfo", store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "s3://key:secret@bucket/c4/?endpoint=http://127.0.0.1:1"}}},
			reason: "StoreUnavailable", inMessage: "user info"},
		{name: "grantpath", store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: st.dir}}},
			scope: c4v1.ScopeGrants, grants: []c4v1.Grant{{Tree: v.ID.String(), Paths: []string{"a/../b"}}},
			reason: "NotGranted", inMessage: "a/../b"},
		{name: "twice", store: c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: st.dir}}},
			reason: "NoProject", inMessage: "is listed by 2 Projects"},
	} {
		ns := pm.newNamespace(t, "met-"+c.name)
		p := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: ns}, Spec: c4v1.ProjectSpec{Namespaces: []string{ns},
			Store: c.store, Scope: c.scope, Grants: c.grants}}
		if err := pm.c.Create(ctx, p); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if c.name == "twice" {
			// A second Project lists the namespace: it belongs to neither.
			second := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: ns + "-second"}, Spec: c4v1.ProjectSpec{Namespaces: []string{ns}, Store: c.store}}
			if err := pm.c.Create(ctx, second); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				var got c4v1.Project
				if cached.Get(ctx, types.NamespacedName{Name: second.Name}, &got) == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the cache never saw the second Project")
				}
			}
		}
		pm.putMat(t, ns, "frames", byID(v.ID))
		reg := &project.Registry{Cache: cached, Secrets: pm.c, Namespace: "c4-system", RefuseLocal: c.refuse}
		r := &MaterializationReconciler{Client: cached, Projects: reg, Retry: time.Second}
		key := types.NamespacedName{Namespace: ns, Name: "frames"}
		var m c4v1.Materialization
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if err := cached.Get(ctx, key, &m); err == nil {
				var got c4v1.Project
				if cached.Get(ctx, types.NamespacedName{Name: ns}, &got) == nil {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the cache never saw the objects", c.name)
			}
		}
		if _, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key}); err != nil {
			t.Fatalf("%s: reconcile: %v", c.name, err)
		}
		if err := pm.c.Get(ctx, key, &m); err != nil {
			t.Fatal(err)
		}
		msg := readyMessage(&m)
		cond := meta.FindStatusCondition(m.Status.Conditions, c4v1.ConditionReady)
		t.Logf("%s: %s %v: %s", c.name, m.Status.Phase, cond != nil && cond.Reason == c.reason, msg)
		if m.Status.Phase != c4v1.PhaseFailed || cond == nil || cond.Reason != c.reason || !strings.Contains(msg, c.inMessage) {
			t.Errorf("%s: the Materialization says %s (%+v), want Failed, %s, naming %q", c.name, m.Status.Phase, cond, c.reason, c.inMessage)
		}
		if strings.Contains(msg, "secret") && c.name == "userinfo" {
			t.Errorf("%s: the message repeats the credentials: %s", c.name, msg)
		}
	}
}

// A Project's escalation values are stated in spec.work.policy.values, the
// one place every policy key is set. The typed spec.work.escalation is
// refused where it is written, naming the keys to use; a stored one is
// still honoured until the field is removed (on or after 2027-01-12).
func TestATypedEscalationIsRefusedOnWrite(t *testing.T) {
	ctx := context.Background()
	name := "esc-" + unique()
	shards := c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "c4d://store:7000"}}}
	typed := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: c4v1.ProjectSpec{Namespaces: []string{name}, Store: shards,
		Work: &c4v1.ProjectWork{Escalation: &c4v1.ProjectEscalation{PressAfter: &metav1.Duration{Duration: time.Hour}}}}}
	err := k8s.Create(ctx, typed)
	if err == nil || !strings.Contains(err.Error(), "spec.work.policy.values") || !strings.Contains(err.Error(), "escalation.pressAfter") {
		k8s.Delete(ctx, typed)
		t.Fatalf("a typed escalation: %v, want a refusal naming spec.work.policy.values and the keys", err)
	}
	values := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: c4v1.ProjectSpec{Namespaces: []string{name}, Store: shards,
		Work: &c4v1.ProjectWork{Policy: &c4v1.ProjectPolicy{Values: map[string]c4v1.PolicyValue{"escalation.pressAfter": "1h"}}}}}
	if err := k8s.Create(ctx, values); err != nil {
		t.Fatalf("the same value in policy.values: %v", err)
	}
	t.Cleanup(func() { k8s.Delete(context.Background(), values) })
}

// A Project's spec.work.policy.values is refused where it is written when
// a key is not a policy key or a value is not its key's form, naming the
// key; before, the API took it and the read fell back to the farm's value
// without a word.
func TestBadPolicyValuesAreRefusedWhereWritten(t *testing.T) {
	ctx := context.Background()
	shards := c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "c4d://store:7000"}}}
	for _, c := range []struct {
		values map[string]c4v1.PolicyValue
		want   string // "" accepted; else the refusal names it
	}{
		{map[string]c4v1.PolicyValue{"escalation.pressAfter": "1h", "asks.max": "2", "agents.submit": "anyone", "answers": "lead, sup"}, ""},
		{map[string]c4v1.PolicyValue{"escalation.pressAftr": "1h"}, "escalation.pressAftr"},
		{map[string]c4v1.PolicyValue{"escalation.pressAfter": "banana"}, "escalation.pressAfter"},
		{map[string]c4v1.PolicyValue{"escalation.pressAfter": "-5m"}, "escalation.pressAfter"},
		{map[string]c4v1.PolicyValue{"asks.max": "0"}, "asks.max"},
		{map[string]c4v1.PolicyValue{"agents.submit": "everyone"}, "agents.submit"},
		{map[string]c4v1.PolicyValue{"submission.pendingFor": "1m"}, "submission.pendingFor"},
		{map[string]c4v1.PolicyValue{"decide.standIn": "allow", "decide.standInBy": "role:farm-admin, person:dana"}, ""},
		{map[string]c4v1.PolicyValue{"decide.standIn": "maybe"}, "decide.standIn"},
	} {
		name := "pv-" + unique()
		p := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: c4v1.ProjectSpec{Namespaces: []string{name}, Store: shards,
			Work: &c4v1.ProjectWork{Policy: &c4v1.ProjectPolicy{Values: c.values}}}}
		err := k8s.Create(ctx, p)
		if err == nil {
			t.Cleanup(func() { k8s.Delete(context.Background(), p) })
		}
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%v: refused: %v", c.values, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%v: %v, want a refusal naming %s", c.values, err, c.want)
		}
	}
}
