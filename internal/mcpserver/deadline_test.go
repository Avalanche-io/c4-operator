package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A caller's deadline that ends while a request to the HUD, or to its
// people's issuer, is under way is the caller's deadline: the error is a
// context.DeadlineExceeded, and the words stay as they were. Before, both
// wrapped the transport's error with %v, and the deadline left the chain.
func TestACallersDeadlineDuringARequestIsADeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL, HTTP: srv.Client()}
	for name, call := range map[string]struct {
		do    func(context.Context) error
		words string
	}{
		"the HUD":             {func(ctx context.Context) error { return c.do(ctx, http.MethodGet, "/x", nil, nil) }, "the HUD at " + srv.URL + " did not answer in the time the caller allowed: "},
		"the people's issuer": {func(ctx context.Context) error { return c.issuer(ctx, http.MethodGet, "/x", nil, nil) }, "the people's issuer at " + srv.URL + " did not answer in the time the caller allowed: "},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		err := call.do(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v, want a context.DeadlineExceeded", name, err)
		}
		if err == nil || !strings.HasPrefix(err.Error(), call.words) {
			t.Errorf("%s: the words changed: %v", name, err)
		}
	}
}
