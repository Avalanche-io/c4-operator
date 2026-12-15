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

// What the agent tools' client says when a request to the HUD or its
// people's issuer fails: unreachable only when nothing could be reached;
// a request the caller's deadline or cancellation ended is said as that.
func TestTheHUDClientSaysWhyARequestFailed(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	goneURL := gone.URL
	gone.Close()

	for _, c := range []struct {
		name, base, words string
		ctx               func() (context.Context, context.CancelFunc)
		cause             error
	}{
		{"the caller's deadline", slow.URL, "did not answer in the time the caller allowed",
			func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 200*time.Millisecond)
			}, context.DeadlineExceeded},
		{"the caller cancelled", slow.URL, "was asked and the caller cancelled before it answered",
			func() (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(context.Background())
				time.AfterFunc(200*time.Millisecond, cancel)
				return ctx, cancel
			}, context.Canceled},
		{"nothing listens", goneURL, "is unreachable",
			func() (context.Context, context.CancelFunc) {
				return context.WithTimeout(context.Background(), 5*time.Second)
			}, nil},
	} {
		cl := &Client{Base: c.base, HTTP: &http.Client{}}
		for who, call := range map[string]func(context.Context) error{
			"the HUD":             func(ctx context.Context) error { return cl.do(ctx, http.MethodGet, "/x", nil, nil) },
			"the people's issuer": func(ctx context.Context) error { return cl.issuer(ctx, http.MethodGet, "/x", nil, nil) },
		} {
			ctx, cancel := c.ctx()
			err := call(ctx)
			cancel()
			if err == nil || !strings.HasPrefix(err.Error(), who+" at "+c.base+" "+c.words+": ") {
				t.Errorf("%s, %s: %v, want %q", c.name, who, err, who+" at "+c.base+" "+c.words)
			}
			if c.cause != nil && !errors.Is(err, c.cause) {
				t.Errorf("%s, %s: %v lost its cause %v", c.name, who, err, c.cause)
			}
		}
	}
}
