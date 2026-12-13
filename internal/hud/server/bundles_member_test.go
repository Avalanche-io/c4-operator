package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A bundle member's fields are exactly what is used, and anything else is
// refused by name, never dropped: a member's prompt (which nothing ever
// read; a resumed member takes its prompt from its own block) and a field
// misspelt alike. Nothing is made.
func TestABundleMemberTakesOnlyWhatIsUsed(t *testing.T) {
	s := bundleFarm(t)
	for body, says := range map[string][]string{
		`{"members": [{"name": "research", "prompt": "carry on"}]}`:     {`"prompt"`, "never used", "its own block"},
		`{"members": ["review", {"name": "research", "kidn": "task"}]}`: {`unknown field "kidn"`},
	} {
		var out map[string]any
		code := call(t, s, http.MethodPost, "/api/v1/bundles/show-a?as=artist", []byte(body), &out)
		msg := fmt.Sprint(out)
		if code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", body, code, msg)
		}
		for _, w := range says {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: the refusal %s does not say %q", body, msg, w)
			}
		}
	}
	var list c4v1.AgentBundleList
	if err := s.Client.List(context.Background(), &list); err != nil || len(list.Items) != 0 {
		t.Errorf("a refused bundle was made: %d bundles", len(list.Items))
	}
}
