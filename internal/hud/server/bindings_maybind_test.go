package server

import (
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/Avalanche-io/c4-operator/hud/api"
)

// GET /api/v1/bindings says whether the viewer may bind a deployment or
// give a binding a new owner (mayBind), by the rule the bind route takes,
// so the Owners tab offers Bind and New owner to exactly the viewers the
// route lets through.
func TestBindingsSayWhoMayBind(t *testing.T) {
	s, g, headers := deploymentFarm(t)
	s.DevViewers["unit0"] = &api.Viewer{User: "unit:show-a/port/0", Projects: []string{"show-a"},
		Unit: &api.UnitViewer{Namespace: "show-a", Job: "port", Unit: "0", Grant: "project"}}
	asAgent := maps.Clone(headers)
	asAgent["X-C4-Client"], asAgent["X-C4-Agent"] = "mcp", "bot"
	for i, c := range []struct {
		name, as string
		headers  map[string]string
		may      bool
	}{
		{"the farm owner", "dana", headers, true},
		{"a person signed in who isn't the farm owner", "noor", headers, false},
		{"a viewer who may not write bindings", "artist", headers, false},
		{"a unit", "unit0", headers, false},
		{"an agent, for the farm owner", "dana", asAgent, false},
	} {
		code, got, _ := g.send(t, http.MethodGet, "/api/v1/bindings?as="+c.as, nil, "", "show-a", c.headers)
		if code != http.StatusOK {
			t.Fatalf("%s: GET %d %v", c.name, code, got)
		}
		if may, _ := got["mayBind"].(bool); may != c.may {
			t.Errorf("%s: mayBind %v, want %v", c.name, got["mayBind"], c.may)
		}
		body := map[string]any{"owner": "noor", "to": fmt.Sprintf("studio/node/w%d", i)}
		code, out, _ := g.send(t, http.MethodPost, "/api/v1/bindings?as="+c.as, body, "", "show-a", c.headers)
		if took := code == http.StatusOK; took != c.may {
			t.Errorf("%s: GET said mayBind %v, and POST /api/v1/bindings answered %d %v", c.name, c.may, code, out)
		}
	}
}

// A viewer who may not bind is told so (403) on a HUD that has no signer
// too: the answer is about the viewer, not about this server.
func TestAViewerWhoMayNotBindHears403WithoutASigner(t *testing.T) {
	s, g, headers := deploymentFarm(t)
	s.Signer = nil
	code, got, _ := g.send(t, http.MethodGet, "/api/v1/bindings?as=artist", nil, "", "show-a", headers)
	if may, _ := got["mayBind"].(bool); code != http.StatusOK || may {
		t.Errorf("GET without a signer: %d, mayBind %v", code, got["mayBind"])
	}
	body := map[string]any{"owner": "noor", "to": "studio/node/w9"}
	if code, out, _ := g.send(t, http.MethodPost, "/api/v1/bindings?as=artist", body, "", "show-a", headers); code != http.StatusForbidden {
		t.Errorf("a viewer who may not write bindings, on a HUD with no signer: %d %v, want 403", code, out)
	}
	if code, out, _ := g.send(t, http.MethodPost, "/api/v1/bindings?as=dana", body, "", "show-a", headers); code != http.StatusServiceUnavailable {
		t.Errorf("the farm owner, on a HUD with no signer: %d %v, want 503", code, out)
	}
}
