package controller

import (
	"context"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4/c4m"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/view"
)

// A Materialization whose source is a changeset restating a folder by a
// different C4 ID alone is refused, naming the folder, and mounts nothing.
// Before, the resolver kept the old folder's contents and its root C4 ID
// claimed the new one's.
func TestAMaterializationOfAFolderByIDOverAnotherIsRefused(t *testing.T) {
	st := newStore(t)
	base := st.ingest(t, map[string]string{"x/a": "a", "keep.txt": "k"})
	target := st.ingest(t, map[string]string{"x/b": "b", "keep.txt": "k"})
	line := *target.Root.Dirs["x/"].Entry
	line.Depth = 0
	patch := c4m.NewManifest()
	patch.AddEntry(&line)
	cs, err := view.EncodeChangeset(base.ID, patch)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.store.PutBytes(context.Background(), cs)
	if err != nil {
		t.Fatal(err)
	}
	ns := newNamespace(t, "byref")
	putProject(t, ns, []string{ns}, st, "", nil)
	putMat(t, ns, "byref", byID(id))
	m := waitMat(t, ns, "byref", c4v1.PhaseFailed, "ResolveFailed")
	if msg := readyMessage(m); !strings.Contains(msg, "x/") || !strings.Contains(msg, "by its C4 ID alone") {
		t.Errorf("the refusal does not name x/: %q", msg)
	}
	if m.Status.ViewID != "" || m.Status.RootID != "" {
		t.Errorf("resolved anyway: view %s, root %s", m.Status.ViewID, m.Status.RootID)
	}
}
