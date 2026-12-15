package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// An answer cut short by the caller's deadline is that deadline: the body
// read's error comes back as itself, not as a JSON error about the half
// that arrived. Before, every body read in the runner dropped its error,
// so a deadline read as "unexpected end of JSON input", and the observed
// sessions' post read as done.
func TestAnAnswerCutShortIsTheDeadlineThatCutIt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `{"pods":[{"pod":`) // half an answer
		w.(http.Flusher).Flush()
		<-r.Context().Done() // the rest never comes
	}))
	defer srv.Close()

	for name, call := range map[string]func(context.Context) error{
		"the offer": func(ctx context.Context) error {
			_, err := OfferMachine(ctx, srv.Client(), srv.URL, "", nil, "laptop-1", "noor")
			return err
		},
		"the pods": func(ctx context.Context) error {
			r := &Runner{HUD: srv.URL, Node: "laptop-1", PodsThroughHUD: true, HUDToken: func() string { return "" }, HTTPClient: srv.Client()}
			_, err := r.ownPods(ctx)
			return err
		},
		"the read itself": func(ctx context.Context) error {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
			resp, err := srv.Client().Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			_, err = readAnswer(resp, 64<<10)
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		err := call(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s, cut short by the caller's deadline: %v, want a context.DeadlineExceeded", name, err)
		}
	}
}
