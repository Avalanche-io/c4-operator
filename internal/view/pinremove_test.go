package view

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/store"
)

// A changeset stored before the pin moved, carried to its parent's new ID
// (ApplyPatchFrom: each entry read against the base it was written over,
// done to the new ID), gives its head's new ID. The fixture
// testdata/pin19c9-removals (gen/main.go's removals, run at 19c97485) is a
// view V and changesets over it that remove, replace or add one thing
// each. Removal is spelled by restating the base's entry exactly, so these
// are the changesets whose meaning rests on the base's entries. The test
// also keeps why they are carried, not reused: the old text applied over
// V's new ID is wrong for exactly the removals of a directory #107 renamed
// (a null-sized frame or a link two directories down), whose size the
// new library records null where the old one summed it, so the removal
// reads as a write of the directory and nothing is removed.
func TestAnOldChangesetCarriedGivesItsHeadsNewID(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join("testdata", "pin19c9-removals")
	ram := store.NewRAM()
	files, err := os.ReadDir(filepath.Join(dir, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, "objects", f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if id, err := ram.Put(bytes.NewReader(data)); err != nil || id.String() != f.Name() {
			t.Fatalf("fixture object %s: %s, %v", f.Name(), id, err)
		}
	}
	index, err := os.ReadFile(filepath.Join(dir, "index.txt"))
	if err != nil {
		t.Fatal(err)
	}
	src := StoreRecords(ram)
	// newID re-identifies a view stored at the old pin and stores its new
	// records, as the migration does.
	newID := func(old c4.ID) c4.ID {
		t.Helper()
		v, err := Reidentify(ctx, old, src, 4)
		if err != nil {
			t.Fatalf("reidentify %s: %v", old, err)
		}
		rs, err := v.Records()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			if _, err := ram.Put(bytes.NewReader(r.Data)); err != nil {
				t.Fatal(err)
			}
		}
		return v.ID
	}
	var v c4.ID
	type step struct {
		name     string
		cs, head c4.ID
	}
	var steps []step
	for _, l := range strings.Split(string(index), "\n") {
		f := strings.Fields(l)
		switch {
		case len(f) == 3 && f[0] == "view" && f[1] == "V":
			v = mustParse(t, f[2])
		case len(f) == 4 && f[0] == "changeset" && f[1] != "V": // V's own is over the empty view
			steps = append(steps, step{f[1], mustParse(t, f[2]), mustParse(t, f[3])})
		}
	}
	if v.IsNil() || len(steps) != 11 {
		t.Fatalf("the fixture names V %s and %d changesets", v, len(steps))
	}
	vNew := newID(v)
	if vNew == v {
		t.Fatal("V is not renamed by the pin, so this tests nothing")
	}
	// Each shape the fixture holds, so a regeneration that drops one fails.
	want := map[string]bool{
		"rm-top-link": true, "rm-deep-link": true, "rm-dir-of-link": true,
		"rm-dir-deep-link": true, "rm-dir-deep-null": true,
		"rm-nested-dir-deep-link": true, "rm-nested-dir-deep-null": true,
		"rm-dir-plain": true, "rm-file": true, "retarget-link": true, "add-file-deep": true,
	}
	for _, s := range steps {
		delete(want, s.name)
		data, err := ReadObject(ram, s.cs)
		if err != nil {
			t.Fatal(err)
		}
		ch, err := ReadChain(data)
		if err != nil || len(ch.Sections) != 1 || ch.Base != v {
			t.Fatalf("%s: %v", s.name, err)
		}
		headNew := newID(s.head)
		got, err := ApplyPatchFrom(ctx, vNew, v, ch.Sections[0].Patch, src)
		switch {
		case err != nil:
			t.Errorf("%s carried to V's new ID: %v", s.name, err)
		case got.ID != headNew:
			t.Errorf("%s carried to V's new ID gives %s, and its head's new ID is %s", s.name, got.ID, headNew)
		}
		as, err := ApplyPatch(ctx, vNew, ch.Sections[0].Patch, src)
		if err != nil && wrongAsText[s.name] {
			// Its text over V's new ID restates a directory by a C4 ID
			// that is no longer the directory's: refused, where until
			// 2026-12-13 it gave a wrong view silently.
			continue
		}
		if err != nil {
			t.Fatalf("%s as text over V's new ID: %v", s.name, err)
		}
		if wrong := as.ID != headNew; wrong != wrongAsText[s.name] {
			t.Errorf("%s as text over V's new ID: wrong %v, measured %v", s.name, wrong, wrongAsText[s.name])
		}
	}
	for name := range want {
		t.Errorf("the fixture has no %s", name)
	}
}

// wrongAsText are the fixture's changesets whose text over V's new ID means
// something else, so they are carried (as text, one that restates a
// directory by its old C4 ID alone is refused, the rest are wrong): each removes a directory #107
// renamed, or (since views record a link's type, lrwxrwxrwx) a link the
// fixture recorded with a null mode, or the directory holding one, whose ID
// that changes.
var wrongAsText = map[string]bool{
	"rm-dir-deep-link": true, "rm-dir-deep-null": true, "rm-nested-dir-deep-link": true, "rm-nested-dir-deep-null": true,
	"rm-top-link": true, "rm-deep-link": true, "rm-dir-of-link": true,
}

// A patch made now, over a view as this library records it, removes what it
// restates: its base's entries as recorded and as projected are the same, so
// reading its meaning against the record changes nothing (ApplyPatch, here
// for a link and a directory holding one, both written with lrwxrwxrwx).
func TestAPatchMadeNowRemovesAsItSays(t *testing.T) {
	ctx := context.Background()
	ram := store.NewRAM()
	src := StoreRecords(ram)
	putBytes(t, ram, EmptyID(), nil)
	put := func(a *Applied) {
		t.Helper()
		for _, r := range a.Records {
			putBytes(t, ram, r.ID, r.Data)
		}
	}
	base, err := Apply(ctx, EmptyID(), []Edit{
		{Path: "tl", Entry: SymlinkEntry("tl", "a/t")},
		{Path: "a/d/l", Entry: SymlinkEntry("l", "../t")},
	}, src)
	if err != nil {
		t.Fatal(err)
	}
	put(base)
	for _, path := range []string{"tl", "a/d/l", "a/d/"} {
		made, err := Apply(ctx, base.ID, []Edit{{Path: path}}, src)
		if err != nil {
			t.Fatal(err)
		}
		put(made)
		ch, err := ReadChain(made.Changeset)
		if err != nil {
			t.Fatal(err)
		}
		again, err := ApplyPatch(ctx, base.ID, ch.Sections[0].Patch, src)
		if err != nil || again.ID != made.ID {
			t.Errorf("removing %s: the patch over its own base gives %s (%v), and the edit made %s", path, again.ID, err, made.ID)
		}
	}
}

func mustParse(t *testing.T, s string) c4.ID {
	t.Helper()
	id, err := c4.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
