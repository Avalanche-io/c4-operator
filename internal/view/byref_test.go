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

// A patch line that restates an existing folder by a different C4 ID alone
// (no children listed) leaves open whether it replaces the folder or only
// its line, and the c4m specification does not settle it; a patch whose
// result would hold a file and a folder of one name has been read by both
// readers as a replacement no line asked for. Both readers refuse both,
// with one message, rather than pick a reading. Anything the operator
// writes lists a changed folder's children and restates what it replaces.
func TestAPatchThatLeavesItsMeaningOpenIsRefused(t *testing.T) {
	ctx := context.Background()
	idOf := func(s string) c4.ID { return c4.Identify(strings.NewReader(s)) }
	file := func(name, content string) *c4m.Entry {
		return FileEntry(name, int64(len(content)), idOf(content), false)
	}
	// The target holds x/ (b) and keep.txt; its records are stored, so a
	// line naming x/ by its C4 ID can be read.
	newTarget := func(ram *store.RAM) *View {
		n := NewNode("")
		n.Dir("x/").Files["b"] = file("b", "b")
		n.Files["keep.txt"] = file("keep.txt", "k")
		v := FromNode(n)
		publish(t, ram, v)
		return v
	}
	byRef := func(tv *View, meta func(*c4m.Entry)) *c4m.Manifest {
		cp := *tv.Root.Dirs["x/"].Entry
		cp.Depth = 0
		if meta != nil {
			meta(&cp)
		}
		m := c4m.NewManifest()
		m.AddEntry(&cp)
		return m
	}
	both := func(t *testing.T, ram *store.RAM, base c4.ID, patch *c4m.Manifest) (applied c4.ID, aerr error, resolved c4.ID, rerr error) {
		t.Helper()
		if a, err := ApplyPatch(ctx, base, patch, StoreRecords(ram)); err != nil {
			aerr = err
		} else {
			applied = a.ID
		}
		cs, err := EncodeChangeset(base, patch)
		if err != nil {
			t.Fatal(err)
		}
		if r, err := FromBytes(cs, ram, Filter{}); err != nil {
			rerr = err
		} else {
			resolved = r.View().ID
		}
		return
	}
	refused := func(t *testing.T, aerr, rerr error, says ...string) {
		t.Helper()
		if aerr == nil || rerr == nil {
			t.Fatalf("taken: ApplyPatch %v, the resolver %v", aerr, rerr)
		}
		if aerr.Error() != rerr.Error() {
			t.Errorf("the readers refuse differently:\n ApplyPatch: %v\n resolver:   %v", aerr, rerr)
		}
		for _, w := range says {
			if !strings.Contains(rerr.Error(), w) {
				t.Errorf("the refusal %q does not say %q", rerr, w)
			}
		}
	}

	t.Run("a folder by ID at a new path is taken", func(t *testing.T) {
		ram := store.NewRAM()
		tv := newTarget(ram)
		base := NewNode("")
		base.Files["keep.txt"] = file("keep.txt", "k")
		bv := FromNode(base)
		publish(t, ram, bv)
		a, aerr, r, rerr := both(t, ram, bv.ID, byRef(tv, nil))
		if aerr != nil || rerr != nil || a != tv.ID || r != tv.ID {
			t.Errorf("ApplyPatch %s %v, the resolver %s %v, want %s", a, aerr, r, rerr, tv.ID)
		}
	})
	t.Run("a folder by ID over a different folder is refused", func(t *testing.T) {
		ram := store.NewRAM()
		tv := newTarget(ram)
		base := NewNode("")
		base.Dir("x/").Files["a"] = file("a", "a")
		base.Files["keep.txt"] = file("keep.txt", "k")
		bv := FromNode(base)
		publish(t, ram, bv)
		_, aerr, _, rerr := both(t, ram, bv.ID, byRef(tv, nil))
		refused(t, aerr, rerr, "x/", "by its C4 ID alone", "list the children that change")
	})
	t.Run("the same folder by ID with other metadata is taken", func(t *testing.T) {
		ram := store.NewRAM()
		tv := newTarget(ram)
		a, aerr, r, rerr := both(t, ram, tv.ID, byRef(tv, func(e *c4m.Entry) { e.Mode = os.ModeDir | 0o755 }))
		if aerr != nil || rerr != nil {
			t.Errorf("refused: ApplyPatch %v, the resolver %v", aerr, rerr)
		}
		_, _ = a, r
	})
	t.Run("a folder written over a file it doesn't remove is refused", func(t *testing.T) {
		ram := store.NewRAM()
		tv := newTarget(ram)
		base := NewNode("")
		base.Files["x"] = file("x", "plain")
		base.Files["keep.txt"] = file("keep.txt", "k")
		bv := FromNode(base)
		publish(t, ram, bv)
		_, aerr, _, rerr := both(t, ram, bv.ID, byRef(tv, nil))
		refused(t, aerr, rerr, "x and x/", "restate")
	})
	t.Run("a file written over a folder it doesn't remove is refused", func(t *testing.T) {
		ram := store.NewRAM()
		base := NewNode("")
		base.Dir("x/").Files["a"] = file("a", "a")
		bv := FromNode(base)
		publish(t, ram, bv)
		patch := c4m.NewManifest()
		patch.AddEntry(file("x", "plain"))
		_, aerr, _, rerr := both(t, ram, bv.ID, patch)
		refused(t, aerr, rerr, "x and x/", "restate")
	})
	// What the operator writes for a kind change restates the old entry,
	// so it is taken, and both readers make what Apply made.
	for name, edits := range map[string][]Edit{
		"Apply's file to folder": {{Path: "x"}, {Path: "x/b", Entry: file("b", "b")}},
		"Apply's folder to file": {{Path: "x/"}, {Path: "x", Entry: file("x", "plain")}},
	} {
		t.Run(name+" is taken", func(t *testing.T) {
			ram := store.NewRAM()
			base := NewNode("")
			if strings.HasSuffix(name, "to folder") {
				base.Files["x"] = file("x", "plain")
			} else {
				base.Dir("x/").Files["a"] = file("a", "a")
			}
			base.Files["keep.txt"] = file("keep.txt", "k")
			bv := FromNode(base)
			publish(t, ram, bv)
			SortEdits(edits)
			applied, err := Apply(ctx, bv.ID, edits, StoreRecords(ram))
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range applied.Records {
				putBytes(t, ram, r.ID, r.Data)
			}
			ch, err := ReadChain(applied.Changeset)
			if err != nil {
				t.Fatal(err)
			}
			a, aerr, r, rerr := both(t, ram, bv.ID, ch.Sections[0].Patch)
			if aerr != nil || rerr != nil || a != applied.ID || r != applied.ID {
				t.Errorf("ApplyPatch %s %v, the resolver %s %v, Apply made %s", a, aerr, r, rerr, applied.ID)
			}
		})
	}
}
