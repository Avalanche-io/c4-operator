package server

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	k8stypes "k8s.io/apimachinery/pkg/types"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/hud/api"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
)

// A binding carries its own proof (spec.signed): a verifier holding only
// the stored binding and the farm's roots can check that the record
// verifies, that it is the record the binding names (spec.record is its
// C4 ID), and that the binding's spec is the one the record signed (its
// subject's digest is the spec's, record and signed left out). A changed
// byte in the record, or a changed spec, fails.
func TestABindingCarriesItsOwnProof(t *testing.T) {
	// the farm binding (POST /farm/binding)
	s, roots := bindFarm(t)
	if code, out := bindCall(s, http.MethodPost, "wrangler", `{"owner": "noor@petrelfinch.example", "to": "laptop-1/*"}`, nil); code != http.StatusOK {
		t.Fatalf("bind the farm: %d %v", code, out)
	}
	checkBindingProof(t, s, roots, c4v1.FarmBindingName)

	// a binding for one deployment (POST /api/v1/bindings)
	s, roots = bindFarm(t)
	g := newActRig(t, s)
	s.DevViewers["dana"] = &api.Viewer{User: "dana", Role: "farm-admin", Projects: []string{"show-a"}}
	if code, out := bindCall(s, http.MethodPost, "wrangler", `{"owner": "dana", "to": "studio/*"}`, nil); code != http.StatusOK {
		t.Fatalf("bind the farm: %d %v", code, out)
	}
	headers := map[string]string{InstallerHeader: testInstallerToken}
	code, out, _ := g.send(t, http.MethodPost, "/api/v1/bindings?as=dana", map[string]any{"owner": "noor", "to": "studio/node/laptop-1"}, "", "show-a", headers)
	if code != http.StatusOK {
		t.Fatalf("bind a node: %d %v", code, out)
	}
	checkBindingProof(t, s, roots, bindingNamedIn(out))
}

func checkBindingProof(t *testing.T, s *Server, roots *x509.CertPool, name string) {
	t.Helper()
	var b c4v1.DeploymentBinding
	if err := s.Client.Get(context.Background(), k8stypes.NamespacedName{Name: name}, &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Spec.Signed) == 0 {
		t.Fatalf("%s: no signed record stored", name)
	}
	v, err := provenance.VerifyBundle(b.Spec.Signed, roots)
	if err != nil {
		t.Fatalf("%s: the stored record does not verify: %v", name, err)
	}
	if id := c4.Identify(bytes.NewReader(b.Spec.Signed)).String(); id != b.Spec.Record {
		t.Errorf("%s: spec.record is %s, but the stored record's C4 ID is %s", name, b.Spec.Record, id)
	}
	spec := b.Spec
	spec.Record, spec.Signed = "", nil
	digest := sha256JSON(spec)
	signed := false
	for _, sub := range v.Subjects {
		if sub.Digest["sha256"] == digest {
			signed = true
		}
	}
	if !signed {
		t.Errorf("%s: the record signs subjects %+v, none the binding's spec (%s)", name, v.Subjects, digest)
	}
	changed := spec
	changed.Owner = "mallory"
	if sha256JSON(changed) == digest {
		t.Errorf("%s: a changed owner gives the same digest", name)
	}

	var bundle provenance.Bundle
	if err := json.Unmarshal(b.Spec.Signed, &bundle); err != nil {
		t.Fatal(err)
	}
	payload, err := base64.StdEncoding.DecodeString(bundle.DSSEEnvelope.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), digest) {
		t.Fatalf("%s: the payload does not carry the spec's digest", name)
	}
	bundle.DSSEEnvelope.Payload = base64.StdEncoding.EncodeToString([]byte(strings.Replace(string(payload), digest, sha256JSON(changed), 1)))
	tampered, _ := json.Marshal(bundle)
	if _, err := provenance.VerifyBundle(tampered, roots); !errors.Is(err, provenance.ErrUntrusted) {
		t.Errorf("%s: a record whose subject was changed verified: %v", name, err)
	}
}
