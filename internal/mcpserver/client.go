// Package mcpserver is the farm's MCP server (DESIGN.md section 13): every
// HUD capability as a tool an agent can call. It is a client of the HUD
// API, so an agent sees and changes exactly what its user could in the
// HUD: the same viewer filtering, the same authorization, the same audit
// Events.
package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Client calls the HUD API as one identity.
type Client struct {
	// Base is the HUD's address, for example http://c4-hud.c4-system.
	Base string
	// Token is the caller's bearer token; empty sends none. TokenFile,
	// when set, is read again at each call for it, so a projected token
	// (a unit's, which the kubelet rotates within the hour) stays current;
	// Token is sent while the file can't be read.
	Token     string
	TokenFile string
	// As selects a development viewer (?as=) on HUDs started with
	// --hud-dev-viewers. Never used in production.
	As string
	// Installer is a local farm's installer token (X-C4-Installer), which
	// its HUD asks of a development viewer.
	Installer string
	// Agent names the agent using this client; the HUD books its
	// controls as "agent/NAME for USER" (X-C4-Agent).
	Agent string
	HTTP  *http.Client
	// Keys keeps the agent's own key (agentkey.go): with it, and a grant
	// in force, the server signs its controls as the agent. nil signs none.
	Keys AgentKeys

	idMu sync.Mutex
	id   *agentID

	// The run tools on the server this client serves (runtools.go):
	// syncMu guards added, each tool's fingerprint.
	server *mcp.Server
	syncMu sync.Mutex
	added  map[string]string
}

// APIError is a HUD error, phrased for an agent to act on.
type APIError struct {
	Status int
	Msg    string
	// Body is the answer as sent, for answers that carry more than an
	// error (a refused submission's errors).
	Body []byte
}

func (e *APIError) Error() string { return e.Msg }

// web is the HUD's own address, where a person acts: what a read tool
// points them at for what only they may do.
func (c *Client) web() string {
	if c == nil || c.Base == "" {
		return "the HUD"
	}
	u := strings.TrimSuffix(c.Base, "/") + "/"
	if c.As != "" {
		u += "?as=" + url.QueryEscape(c.As)
	}
	return u
}

func (c *Client) url(path string) string {
	u := strings.TrimSuffix(c.Base, "/") + "/api/v1" + path
	if c.As != "" {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + "as=" + url.QueryEscape(c.As)
	}
	return u
}

// agentKey carries, in a call's context, the agent its requests name
// (X-C4-Agent) in place of the client's: a lead's tools name its session.
type agentKey struct{}

// asAgent is ctx with its requests naming agent.
func asAgent(ctx context.Context, agent string) context.Context {
	return context.WithValue(ctx, agentKey{}, agent)
}

// agentOf is the agent ctx's requests name, else def.
func agentOf(ctx context.Context, def string) string {
	if a, ok := ctx.Value(agentKey{}).(string); ok && a != "" {
		return a
	}
	return def
}

// actKey carries, in a call's context, the signed act its request
// carries (X-C4-Act).
type actKey struct{}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url(path), rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	// The HUD notes the client in its signed control records.
	req.Header.Set("X-C4-Client", "mcp")
	if c.Installer != "" {
		req.Header.Set("X-C4-Installer", c.Installer)
	}
	if a := agentOf(ctx, c.Agent); a != "" {
		req.Header.Set("X-C4-Agent", a)
	}
	if act, _ := ctx.Value(actKey{}).([]byte); act != nil {
		req.Header.Set("X-C4-Act", base64.StdEncoding.EncodeToString(act))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if t := c.token(); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	hc := c.HTTP
	if hc == nil {
		// A call with a deadline of its own (a submission, which the HUD
		// may take two minutes to make) is bounded by it alone.
		hc = &http.Client{Timeout: 30 * time.Second}
		if _, ok := ctx.Deadline(); ok {
			hc = &http.Client{}
		}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return notAnswered("the HUD at "+c.Base, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(data, &e)
		return &APIError{Status: resp.StatusCode, Msg: advise(resp.StatusCode, path, e.Error), Body: data}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// advise turns an HTTP failure into a next step.
func advise(status int, path, msg string) string {
	if msg == "" {
		msg = http.StatusText(status)
	}
	switch status {
	case http.StatusNotFound:
		if strings.HasPrefix(path, "/jobs/") {
			return msg + ". Job names are namespace/name; call c4_list_jobs to see the jobs you can see."
		}
		return msg + "."
	case http.StatusUnauthorized:
		return msg + ". The MCP server needs a bearer token for the HUD (--token-file), or must be reached through the SSO proxy."
	case http.StatusForbidden:
		return msg + ". Your Kubernetes permissions do not allow this change; ask someone who may patch it."
	case http.StatusConflict:
		return msg + ". The object changed while you were editing it; read it again and retry."
	case http.StatusBadRequest:
		return msg + "."
	}
	return fmt.Sprintf("the HUD answered %d: %s", status, msg)
}

func remarshal(in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func asMaps(v any) []map[string]any {
	out := []map[string]any{}
	if a, ok := v.([]any); ok {
		for _, x := range a {
			if m, ok := x.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func toInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}

// token is the bearer token to send now: TokenFile's, read afresh, else
// Token.
func (c *Client) token() string {
	if c.TokenFile != "" {
		if b, err := os.ReadFile(c.TokenFile); err == nil && strings.TrimSpace(string(b)) != "" {
			return strings.TrimSpace(string(b))
		}
	}
	return c.Token
}

// notAnswered says why a request to who failed: the caller's own deadline
// or cancellation ended it, or nothing could be reached; "unreachable"
// only for the last. The error keeps its cause.
func notAnswered(who string, err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s did not answer in the time the caller allowed: %w", who, err)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s was asked and the caller cancelled before it answered: %w", who, err)
	}
	return fmt.Errorf("%s is unreachable: %w", who, err)
}
