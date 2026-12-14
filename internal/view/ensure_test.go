package view

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"
	"github.com/Avalanche-io/c4/store"
)

// A folder line carrying the empty listing's C4 ID, no children listed,
// over a folder that holds entries says only that the folder exists: both
// readers keep what it holds, so the description's C4 ID keeps the line
// that describes it. Before, the resolver's description ID hashed the line
// as written, naming the folder empty while its view held files.
func TestAnEmptyFolderLineOverAFullOneKeepsItsLine(t *testing.T) {
	ctx := context.Background()
	idA := c4.Identify(strings.NewReader("a"))
	setup := func(t *testing.T, holdsA bool) (*store.RAM, *View) {
		ram := store.NewRAM()
		base := NewNode("")
		x := base.Dir("x/")
		if holdsA {
			x.Files["a"] = FileEntry("a", 1, idA, false)
		}
		base.Files["keep.txt"] = FileEntry("keep.txt", 1, idA, false)
		bv := FromNode(base)
		publish(t, ram, bv)
		putBytes(t, ram, emptyID, nil)
		return ram, bv
	}
	emptyLine := func(bv *View, meta func(*c4m.Entry)) *c4m.Manifest {
		line := *bv.Root.Dirs["x/"].Entry
		line.Depth, line.C4ID, line.Size = 0, emptyID, 0
		if meta != nil {
			meta(&line)
		}
		m := c4m.NewManifest()
		m.AddEntry(&line)
		return m
	}

	t.Run("over a folder holding a file", func(t *testing.T) {
		ram, bv := setup(t, true)
		before, err := FromID(bv.ID, ram, Filter{})
		if err != nil {
			t.Fatal(err)
		}
		patch := emptyLine(bv, nil)
		a, err := ApplyPatch(ctx, bv.ID, patch, StoreRecords(ram))
		if err != nil || a.ID != bv.ID {
			t.Fatalf("ApplyPatch: %v, %v, want the base %s unchanged", a, err, bv.ID)
		}
		cs, err := EncodeChangeset(bv.ID, patch)
		if err != nil {
			t.Fatal(err)
		}
		r, err := FromBytes(cs, ram, Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if r.View().ID != bv.ID {
			t.Errorf("the resolver's view %s, want the base %s unchanged", r.View().ID, bv.ID)
		}
		if r.RootID != before.RootID {
			t.Errorf("the description's C4 ID %s, want the base's %s: it names x/ empty while x/a is held", r.RootID, before.RootID)
		}
	})
	t.Run("over an empty folder, with another mode, is a modification", func(t *testing.T) {
		ram, bv := setup(t, false)
		before, err := FromID(bv.ID, ram, Filter{})
		if err != nil {
			t.Fatal(err)
		}
		cs, err := EncodeChangeset(bv.ID, emptyLine(bv, func(e *c4m.Entry) { e.Mode = os.ModeDir | 0o755 }))
		if err != nil {
			t.Fatal(err)
		}
		r, err := FromBytes(cs, ram, Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if r.RootID == before.RootID {
			t.Errorf("the line's mode did not reach the description: %s", r.RootID)
		}
	})
}
