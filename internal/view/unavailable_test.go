package view

import (
	"errors"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
)

// A listing the c4m library refuses (here, an entry named ".") has no
// canonical text, so it has no C4 ID: the folder's ID is the nil ID,
// "unavailable", never the empty listing's, which would say the folder is
// empty while it names content. Its record is refused before any store
// sees it, naming the entry.
func TestAListingCoreRefusesIsUnavailableNeverEmpty(t *testing.T) {
	id := c4.Identify(strings.NewReader("feathers"))
	for name, build := range map[string]func() *Node{
		"at the root": func() *Node {
			n := NewNode("")
			n.Files["."] = FileEntry(".", 8, id, false)
			n.Files["a.txt"] = FileEntry("a.txt", 8, id, false)
			return n
		},
		"one level down": func() *Node {
			n := NewNode("")
			n.Dir("sub/").Files["."] = FileEntry(".", 8, id, false)
			n.Dir("sub/").Files["b.txt"] = FileEntry("b.txt", 8, id, false)
			n.Files["a.txt"] = FileEntry("a.txt", 8, id, false)
			return n
		},
	} {
		n := build()
		n.Identify()
		bad := n
		if sub := n.Lookup("sub/"); sub != nil {
			bad = sub
		}
		if got := bad.Entry.C4ID; got == emptyID {
			t.Errorf("%s: the folder holding . reads as the empty listing", name)
		} else if !got.IsNil() {
			t.Errorf("%s: the folder holding . has the C4 ID %s, want the nil ID", name, got)
		}
		recs, err := n.Records()
		var nrb *NotReadBack
		if err == nil {
			t.Errorf("%s: recorded, %d records", name, len(recs))
		} else if !errors.As(err, &nrb) || !strings.HasSuffix(nrb.Entry, ".") {
			t.Errorf("%s: refused as %v, want the entry . named", name, err)
		}
	}
}
