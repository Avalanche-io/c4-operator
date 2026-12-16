package controller

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/internal/view"
)

// A Materialization whose source description carries a folder by
// reference under the byte ID of a patch over a base (a fragment) is
// refused, naming the folder, and mounts nothing. Where the project has
// grants, the resolve for the grant check meets it first. Before, the
// fragment's entries were mounted as the folder's contents and its base
// never built.
func TestAMaterializationOfAFolderNamingAFragmentIsRefused(t *testing.T) {
	ctx := context.Background()
	st := newStore(t)
	base := st.ingest(t, map[string]string{"a.txt": "a"})
	// x.txt's bytes are in the store, so nothing but the listing check
	// stands between the fragment and a mount.
	st.ingest(t, map[string]string{"elsewhere/x.txt": "x"})
	patch := c4m.NewManifest()
	patch.AddEntry(view.FileEntry("x.txt", 1, c4.Identify(strings.NewReader("x")), false))
	cs, err := view.EncodeChangeset(base.ID, patch)
	if err != nil {
		t.Fatal(err)
	}
	frag, err := st.store.PutBytes(ctx, cs)
	if err != nil {
		t.Fatal(err)
	}
	desc := c4m.NewManifest()
	desc.AddEntry(&c4m.Entry{Name: "a.txt", Size: 1, C4ID: c4.Identify(strings.NewReader("a")), Timestamp: c4m.NullTimestamp()})
	desc.AddEntry(&c4m.Entry{Name: "sub/", Size: -1, C4ID: frag, Timestamp: c4m.NullTimestamp()})
	data, err := c4m.Marshal(desc)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.store.PutBytes(ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	if id != c4.Identify(bytes.NewReader(data)) {
		t.Fatal("the store's ID is not the description's")
	}
	// Without grants the mount's resolve refuses; with grants the resolve
	// for the grant check meets it first, and says so.
	for _, c := range []struct {
		ns     string
		scope  c4v1.Scope
		grants []c4v1.Grant
		also   string
	}{
		{"fragfolder", "", nil, ""},
		{"fragfolder-granted", c4v1.ScopeGrants, []c4v1.Grant{{Tree: id.String()}}, "to match it against the project's grants"},
	} {
		ns := newNamespace(t, c.ns)
		putProject(t, ns, []string{ns}, st, c.scope, c.grants)
		putMat(t, ns, "frag", byID(id))
		m := waitMat(t, ns, "frag", c4v1.PhaseFailed, "ResolveFailed")
		msg := readyMessage(m)
		for _, want := range []string{"sub/", frag.String(), "a patch over a base, not a listing", c.also} {
			if !strings.Contains(msg, want) {
				t.Errorf("%s: the refusal does not say %q: %q", c.ns, want, msg)
			}
		}
		if m.Status.ViewID != "" {
			t.Errorf("%s: resolved anyway: view %s", c.ns, m.Status.ViewID)
		}
	}
}
