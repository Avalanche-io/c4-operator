package server

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4-operator/hud/api"
	c4view "github.com/Avalanche-io/c4-operator/internal/view"
)

// A view's path is names, each one a c4m name: a path of "." names no
// entry, so it is refused like "..", never recorded. Before, a file, link
// or folder at "." beside a real file was taken, and the view was recorded
// under the empty listing's C4 ID while it named content.
func TestAViewPathOfDotIsRefused(t *testing.T) {
	s := submitFarm(t)
	b := []byte("feathers")
	id := c4.Identify(bytes.NewReader(b)).String()
	if code := call(t, s, http.MethodPut, "/api/v1/objects/show-a/"+id+"?as=artist", b, nil); code != 200 {
		t.Fatalf("upload: %d", code)
	}
	file := api.ViewFile{Path: "a.txt", ID: id, Size: int64(len(b))}
	var ok api.ViewResponse
	if code := call(t, s, http.MethodPost, "/api/v1/views/show-a?as=artist", api.ViewRequest{Files: []api.ViewFile{file}}, &ok); code != 200 || ok.View == "" {
		t.Fatalf("the control: %d %+v", code, ok)
	}
	for name, req := range map[string]api.ViewRequest{
		"a file at .":   {Files: []api.ViewFile{{Path: ".", ID: id, Size: int64(len(b))}, file}},
		"a link at .":   {Files: []api.ViewFile{file}, Links: []api.ViewLink{{Path: ".", Target: "a.txt"}}},
		"a folder ./":   {Files: []api.ViewFile{file}, Dirs: []string{"./"}},
		"a folder .":    {Files: []api.ViewFile{file}, Dirs: []string{"."}},
		"a file at ./a": {Files: []api.ViewFile{{Path: "./a", ID: id, Size: int64(len(b))}}},
	} {
		var out map[string]any
		code := call(t, s, http.MethodPost, "/api/v1/views/show-a?as=artist", req, &out)
		msg := fmt.Sprint(out)
		if code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", name, code, msg)
		}
		if !strings.Contains(msg, "not a clean relative file path") {
			t.Errorf("%s: the refusal %s does not name the path", name, msg)
		}
		if strings.Contains(msg, c4view.EmptyID().String()) {
			t.Errorf("%s: recorded as the empty tree: %s", name, msg)
		}
	}
}
