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

// A caller's deadline that ends while a request is under way is the
// caller's deadline: the error is a context.DeadlineExceeded, as one that
// ends during a wait is, so the owner check (UpKeysCheck) and every other
// caller can tell it from a farm that could not be reached. The words stay
// as they were. Before, both of the client's request paths wrapped the
// transport's error with %v, and the deadline left the chain.
func TestACallersDeadlineDuringARequestIsADeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL, HTTP: srv.Client()}
	for name, call := range map[string]func(context.Context) error{
		"request": func(ctx context.Context) error {
			resp, err := c.request(ctx, http.MethodGet, "/book/farm", nil, -1, "")
			if resp != nil {
				resp.Body.Close()
			}
			return err
		},
		"send": func(ctx context.Context) error {
			return c.send(ctx, apiPrefix, http.MethodGet, "/book/farm", nil, "", nil)
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		err := call(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v, want a context.DeadlineExceeded", name, err)
		}
		if err == nil || !strings.HasPrefix(err.Error(), "the farm at "+srv.URL+" did not answer in the time the caller allowed: ") {
			t.Errorf("%s: the words changed: %v", name, err)
		}
	}
}
