package view

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"
	"github.com/Avalanche-io/c4/scan"
	"github.com/Avalanche-io/c4/store"
)

// storeListings stores m as `c4 id -s` stores a description: each folder's
// one-level listing under its own C4 ID, the root's under m's.
func storeListings(t *testing.T, ram *store.RAM, m *c4m.Manifest) {
	t.Helper()
	put := func(children []*c4m.Entry) c4.ID {
		l := c4m.NewManifest()
		for _, e := range children {
			c := *e
			c.Depth = 0
			l.AddEntry(&c)
		}
		var b bytes.Buffer
		if err := l.WriteCanonical(&b); err != nil {
			t.Fatal(err)
		}
		id := c4.Identify(bytes.NewReader(b.Bytes()))
		putBytes(t, ram, id, b.Bytes())
		return id
	}
	var top []*c4m.Entry
	for _, e := range m.Entries {
		if e.Depth == 0 {
			top = append(top, e)
		}
		if e.IsDir() {
			if id := put(m.Children(e)); id != e.C4ID {
				t.Fatalf("stored listing of %s hashes to %s; its line says %s", e.Name, id, e.C4ID)
			}
		}
	}
	if id := put(top); id != m.ComputeC4ID() {
		t.Fatalf("stored root listing hashes to %s; the description's ID is %s", id, m.ComputeC4ID())
	}
}

// staleFolderCase makes a dated tree A (a.txt, sub/s.txt), its scan, and a
// patch to B (sub/new.txt added) whose sub/ line states what A's sub/ held:
// the line a writer that read sub/ as A's (a one-level description, c4 diff
// of a `c4 cat` of a stored ID) writes. good is the same patch with sub/'s
// line as B's scan gives it.
func staleFolderCase(t *testing.T) (a, b *c4m.Manifest, good, stale *c4m.Manifest) {
	t.Helper()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "s.txt"), []byte("s"), 0o644)
	a = scanMode(t, dir, scan.ModeFull)
	os.WriteFile(filepath.Join(dir, "sub", "new.txt"), []byte("n"), 0o644)
	b = scanMode(t, dir, scan.ModeFull)
	good = c4m.PatchDiff(a, b).Patch
	stale = good.Copy()
	var aSub *c4m.Entry
	for _, e := range a.Entries {
		if e.Depth == 0 && e.Name == "sub/" {
			aSub = e
		}
	}
	n := 0
	for _, e := range stale.Entries {
		if e.Depth == 0 && e.Name == "sub/" {
			e.C4ID, e.Size = aSub.C4ID, aSub.Size
			n++
		}
	}
	if aSub == nil || n != 1 {
		t.Fatalf("the patch restates sub/ %d times (A has it: %v)", n, aSub != nil)
	}
	return a, b, good, stale
}

// A section whose folder line, with children under it, states a size and
// C4 ID its contents don't give is refused, naming the folder and both
// sets of values; resolved, the description would claim a folder nobody
// described. The same patch with the line its contents give resolves to B.
func TestARestatedFolderLineIsCheckedOverAStoredBase(t *testing.T) {
	a, b, good, stale := staleFolderCase(t)
	ram := store.NewRAM()
	storeListings(t, ram, a)
	goodCS, err := EncodeChangeset(a.ComputeC4ID(), good)
	if err != nil {
		t.Fatal(err)
	}
	r, err := FromBytes(goodCS, ram, Filter{})
	if err != nil {
		t.Fatalf("the patch with sub/'s line as B gives it: %v", err)
	}
	if r.RootID != b.ComputeC4ID() {
		t.Fatalf("it resolves to %s; B is %s", r.RootID, b.ComputeC4ID())
	}
	staleCS, err := EncodeChangeset(a.ComputeC4ID(), stale)
	if err != nil {
		t.Fatal(err)
	}
	r, err = FromBytes(staleCS, ram, Filter{})
	if err == nil {
		t.Fatalf("a patch whose sub/ line states A's folder over B's contents resolved, its RootID %s (B is %s)", r.RootID, b.ComputeC4ID())
	}
	for _, want := range []string{"sub/", a.Entries[1].C4ID.String()} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not name %s: %v", want, err)
		}
	}
	// Stored and named by its ID, and as the second section of a chain.
	id := c4.Identify(bytes.NewReader(staleCS))
	putBytes(t, ram, id, staleCS)
	if _, err := FromID(id, ram, Filter{}); err == nil {
		t.Fatal("the stored patch resolved")
	}
}

// Left as it was: a folder line restated byte for byte with children
// under it stands as stated (that is held for a ruling), and a folder line
// with a null C4 ID states nothing to check.
func TestUncheckedFolderLinesStayAsTheyWere(t *testing.T) {
	a, _, good, _ := staleFolderCase(t)
	ram := store.NewRAM()
	storeListings(t, ram, a)
	var aSub *c4m.Entry
	for _, e := range a.Entries {
		if e.Depth == 0 && e.Name == "sub/" {
			aSub = e
		}
	}
	same := good.Copy()
	null := good.Copy()
	for _, e := range same.Entries {
		if e.Depth == 0 && e.Name == "sub/" {
			*e = *aSub // byte for byte the base's line
		}
	}
	for _, e := range null.Entries {
		if e.Depth == 0 && e.Name == "sub/" {
			e.C4ID, e.Size = c4.ID{}, -1
		}
	}
	for name, p := range map[string]*c4m.Manifest{"restated byte for byte": same, "a null C4 ID": null} {
		cs, err := EncodeChangeset(a.ComputeC4ID(), p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := FromBytes(cs, ram, Filter{}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
