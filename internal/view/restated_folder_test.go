package view

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// The times the cases' trees carry: settled, so every description, and
// every RootID, is the same on every machine, whatever second the test
// runs in.
var (
	timeA = time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	timeB = time.Date(2026, 12, 2, 6, 0, 0, 0, time.UTC)
)

// staleFolderCase makes a dated tree A (a.txt, sub/s.txt, every entry at
// timeA), its scan, and a patch to B (sub/new.txt added) whose sub/ line
// states what A's sub/ held: the line a writer that read sub/ as A's (a
// one-level description, c4 diff of a `c4 cat` of a stored ID) writes. In
// B, sub/ and new.txt are at timeB, so that stale line differs from A's
// own line by its time; with sameFolderTime, sub/ keeps timeA, and the
// stale line is A's line byte for byte (the held case). good is the same
// patch with sub/'s line as B's scan gives it.
func staleFolderCase(t *testing.T, sameFolderTime bool) (a, b *c4m.Manifest, good, stale *c4m.Manifest) {
	t.Helper()
	dir := t.TempDir()
	at := func(when time.Time, paths ...string) {
		for _, p := range paths {
			if err := os.Chtimes(filepath.Join(dir, p), when, when); err != nil {
				t.Fatal(err)
			}
		}
	}
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "s.txt"), []byte("s"), 0o644)
	at(timeA, "a.txt", "sub/s.txt", "sub", ".")
	a = scanMode(t, dir, scan.ModeFull)
	os.WriteFile(filepath.Join(dir, "sub", "new.txt"), []byte("n"), 0o644)
	at(timeB, "sub/new.txt")
	if sameFolderTime {
		at(timeA, "sub")
	} else {
		at(timeB, "sub")
	}
	at(timeA, ".")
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
	a, b, good, stale := staleFolderCase(t, false)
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

// Held for a ruling, and pinned here on purpose: a folder line restated
// byte for byte with children under it stands as stated, as core 1.0.28
// lets it stand. This is the case a stale patch meets when the folder's
// time did not change (in a view, which carries no times, always): the
// line stating A's size and C4 ID is then A's line exactly. It resolves,
// and its description's RootID keeps the stated line.
func TestAFolderLineRestatedByteForByteStandsAsStated(t *testing.T) {
	a, _, _, stale := staleFolderCase(t, true)
	var aSub, staleSub *c4m.Entry
	for _, e := range a.Entries {
		if e.Depth == 0 && e.Name == "sub/" {
			aSub = e
		}
	}
	for _, e := range stale.Entries {
		if e.Depth == 0 && e.Name == "sub/" {
			staleSub = e
		}
	}
	if !entriesIdentical(aSub, staleSub) {
		t.Fatalf("the case is not a byte-for-byte restatement: A %q, patch %q", aSub.Canonical(), staleSub.Canonical())
	}
	ram := store.NewRAM()
	storeListings(t, ram, a)
	cs, err := EncodeChangeset(a.ComputeC4ID(), stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FromBytes(cs, ram, Filter{}); err != nil {
		t.Fatalf("a folder line restated byte for byte was refused: %v", err)
	}
}

// A folder line with a null C4 ID states nothing to check, and resolves.
func TestAFolderLineWithANullIDIsNotChecked(t *testing.T) {
	a, _, good, _ := staleFolderCase(t, false)
	ram := store.NewRAM()
	storeListings(t, ram, a)
	null := good.Copy()
	for _, e := range null.Entries {
		if e.Depth == 0 && e.Name == "sub/" {
			e.C4ID, e.Size = c4.ID{}, -1
		}
	}
	cs, err := EncodeChangeset(a.ComputeC4ID(), null)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := FromBytes(cs, ram, Filter{}); err != nil {
		t.Fatalf("a null C4 ID: %v", err)
	}
}
