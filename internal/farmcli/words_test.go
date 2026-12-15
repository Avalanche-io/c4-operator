package farmcli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// What the client says when a request to the farm fails: a farm it could
// not reach is unreachable; one that did not answer before the caller's
// own deadline, or before the caller cancelled, is said as that, since a
// person reading "unreachable" checks their network. The error keeps its
// cause either way.
func TestTheFarmClientSaysWhyARequestFailed(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	goneURL := gone.URL
	gone.Close() // nothing listens there now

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
		for path, call := range map[string]func(context.Context) error{
			"request": func(ctx context.Context) error {
				resp, err := cl.request(ctx, http.MethodGet, "/book/farm", nil, -1, "")
				if resp != nil {
					resp.Body.Close()
				}
				return err
			},
			"send": func(ctx context.Context) error {
				return cl.send(ctx, apiPrefix, http.MethodGet, "/book/farm", nil, "", nil)
			},
		} {
			ctx, cancel := c.ctx()
			err := call(ctx)
			cancel()
			if err == nil || !strings.HasPrefix(err.Error(), "the farm at "+c.base+" "+c.words+": ") {
				t.Errorf("%s, %s: %v, want %q", c.name, path, err, "the farm at "+c.base+" "+c.words)
			}
			if c.cause != nil && !errors.Is(err, c.cause) {
				t.Errorf("%s, %s: %v lost its cause %v", c.name, path, err, c.cause)
			}
		}
	}
}
