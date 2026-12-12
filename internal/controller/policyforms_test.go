package controller

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/work/policy"
)

// samples gives values of f that policy reads and values it does not.
func samples(f policy.Form) (good, bad []string) {
	switch f.Kind {
	case policy.FormDuration:
		good = []string{f.Least, "90m", " 2h "}
		bad = []string{"banana", "5", "-1s"}
		if f.Least != "0s" {
			bad = append(bad, "0s")
		}
	case policy.FormInteger:
		n, _ := strconv.Atoi(f.Least)
		good = []string{f.Least, strconv.Itoa(n + 7)}
		bad = []string{strconv.Itoa(n - 1), "x", "1.5"}
	case policy.FormOneOf:
		good = f.OneOf
		bad = []string{"nope", ""}
	case policy.FormText:
		good = []string{"lead, sup", "anything"}
	}
	return good, bad
}

// The Project CRD's rules on spec.work.policy.values are policy.Forms: for
// every key, a value the table reads is accepted by the API server and a
// value it doesn't is refused, naming the key; and the rule's list of keys
// is the table's. So the rules and the table can't drift apart.
func TestPolicyValuesRulesArePolicyForms(t *testing.T) {
	ctx := context.Background()
	shards := c4v1.ProjectStore{Shards: []c4v1.StoreShard{{Name: "s0", URL: "c4d://store:7000"}}}
	try := func(key, v string) error {
		name := "pf-" + unique()
		p := &c4v1.Project{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: c4v1.ProjectSpec{Namespaces: []string{name}, Store: shards,
			Work: &c4v1.ProjectWork{Policy: &c4v1.ProjectPolicy{Values: map[string]c4v1.PolicyValue{key: c4v1.PolicyValue(v)}}}}}
		err := k8s.Create(ctx, p)
		if err == nil {
			k8s.Delete(ctx, p)
		}
		return err
	}
	keys := make([]string, 0, len(policy.Forms))
	for k := range policy.Forms {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		f := policy.Forms[k]
		good, bad := samples(f)
		for _, v := range good {
			if !policy.Valid(k, strings.TrimSpace(v)) {
				t.Errorf("%s %q: the sample is not %s by policy's own check", k, v, f)
			}
			if err := try(k, v); err != nil {
				t.Errorf("%s %q (%s): refused: %v", k, v, f, err)
			}
		}
		for _, v := range bad {
			if policy.Valid(k, strings.TrimSpace(v)) {
				t.Errorf("%s %q: policy reads it, so it is no bad sample of %s", k, v, f)
			}
			if err := try(k, v); err == nil || !strings.Contains(err.Error(), k) {
				t.Errorf("%s %q (%s): %v, want a refusal naming the key", k, v, f, err)
			}
		}
	}

	b, err := os.ReadFile(filepath.Join("..", "..", "config", "crd", "c4.avalanche.io_projects.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var crd apiextv1.CustomResourceDefinition
	if err := yaml.Unmarshal(b, &crd); err != nil {
		t.Fatal(err)
	}
	vals := crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties["spec"].Properties["work"].Properties["policy"].Properties["values"]
	var rule string
	for _, r := range vals.XValidations {
		if strings.Contains(r.MessageExpression, "is not a policy key") {
			rule = r.Rule
		}
	}
	m := regexp.MustCompile(`k in \[([^\]]*)\]`).FindStringSubmatch(rule)
	if m == nil {
		t.Fatalf("no unknown-key rule with a key list on spec.work.policy.values: %q", rule)
	}
	var listed []string
	for _, q := range strings.Split(m[1], ",") {
		listed = append(listed, strings.Trim(strings.TrimSpace(q), "'"))
	}
	sort.Strings(listed)
	if strings.Join(listed, " ") != strings.Join(keys, " ") {
		t.Fatalf("the rule's keys:\n%v\npolicy.Forms:\n%v", listed, keys)
	}
	if vals.MaxProperties == nil || vals.AdditionalProperties == nil || vals.AdditionalProperties.Schema == nil || vals.AdditionalProperties.Schema.MaxLength == nil {
		t.Fatal("spec.work.policy.values has no bound on its size or its values' length: the rules' cost needs both")
	}
}
