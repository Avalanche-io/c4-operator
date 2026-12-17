package view

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"
)

// The resolver keeps the description's top level alone, each folder by
// its C4 ID, and follows a section with only what the section says about
// that level. c4 from 1.0.28 refuses to apply a section that changes
// something under a folder a description carries by reference (it would
// take the section's entries for the folder), and the description never
// needed them: it is the root's one-level listing.
func TestTopLevelPatchSaysOnlyWhatChangesAtTheTop(t *testing.T) {
	id := func(s string) c4.ID { return c4.Identify(strings.NewReader(s)) }
	when := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	dir := func(name string, depth int, cid c4.ID, size int64) *c4m.Entry {
		return &c4m.Entry{Name: name, Depth: depth, Mode: os.ModeDir | 0o755, Timestamp: when, Size: size, C4ID: cid}
	}
	file := func(name string, depth int, body string) *c4m.Entry {
		return &c4m.Entry{Name: name, Depth: depth, Mode: 0o644, Timestamp: when, Size: int64(len(body)), C4ID: id(body)}
	}
	manifest := func(es ...*c4m.Entry) *c4m.Manifest {
		m := c4m.NewManifest()
		for _, e := range es {
			m.AddEntry(e)
		}
		return m
	}
	desc := manifest(
		file("keep.txt", 0, "k"),
		file("old.txt", 0, "o"),
		dir("a/", 0, id("a1"), 100),
		dir("b/", 0, id("b1"), 200),
	)
	lines := func(m *c4m.Manifest) []string {
		var out []string
		for _, e := range m.Entries {
			if e.Depth != 0 {
				t.Errorf("%s at depth %d: the patch for the description lists only its top level", e.Name, e.Depth)
			}
			out = append(out, e.Canonical())
		}
		return out
	}
	for _, c := range []struct {
		name  string
		patch *c4m.Manifest
		want  []*c4m.Entry
	}{
		{"a folder restated with another line, children under it: the line alone",
			manifest(dir("a/", 0, id("a2"), 101), file("n.txt", 1, "n")),
			[]*c4m.Entry{dir("a/", 0, id("a2"), 101)}},
		{"a folder line repeated byte for byte, children under it: nothing new at the top",
			manifest(dir("b/", 0, id("b1"), 200), dir("s/", 1, id("s2"), 50), file("g.txt", 2, "g")),
			nil},
		{"a new folder with children: its line alone",
			manifest(dir("c/", 0, id("c1"), 30), file("x.txt", 1, "x")),
			[]*c4m.Entry{dir("c/", 0, id("c1"), 30)}},
		{"a file's own line (its removal) and a changed file: kept",
			manifest(file("old.txt", 0, "o"), file("keep.txt", 0, "k2")),
			[]*c4m.Entry{file("old.txt", 0, "o"), file("keep.txt", 0, "k2")}},
		{"a line that says only that a held folder exists: not the description's",
			manifest(dir("a/", 0, emptyID, 0)),
			nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := lines(topLevelPatch(desc, c.patch))
			want := lines(manifest(c.want...))
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			// And it applies to the one-level description, which c4 refuses
			// for a section that changes something under a folder it carries
			// by reference.
			c4m.ApplyPatch(desc, topLevelPatch(desc, c.patch))
		})
	}
}

// A changeset as this system writes it, changing something under a folder
// at any depth, resolves to the view it makes, and its RootID is that
// view's description. With c4 1.0.28 each of these panicked in the
// resolver's description step before topLevelPatch.
func TestAChangesetUnderAFolderResolvesWithC4_1_0_28(t *testing.T) {
	ctx := context.Background()
	tree := t.TempDir()
	for _, p := range []string{"h.txt", "a/f.txt", "a/s/g.txt", "a/s/t/u.txt", "b/g.txt"} {
		full := filepath.Join(tree, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(p+"\n"), 0o644)
	}
	v, err := ScanDir(tree)
	if err != nil {
		t.Fatal(err)
	}
	recs, err := v.Records()
	if err != nil {
		t.Fatal(err)
	}
	st := objStore{}
	for _, r := range recs {
		st[r.ID] = r.Data
	}
	n := []byte("n\n")
	nid := c4.Identify(bytes.NewReader(n))
	for _, c := range []struct {
		name  string
		edits []Edit
	}{
		{"a file three folders down changed", []Edit{{Path: "a/s/t/u.txt", Entry: FileEntry("", int64(len(n)), nid, false)}}},
		{"a file added beside others in a nested folder", []Edit{{Path: "a/s/n.txt", Entry: FileEntry("", int64(len(n)), nid, false)}}},
		{"a nested folder removed", []Edit{{Path: "a/s/"}}},
		{"a new top-level folder with a file", []Edit{{Path: "c/n.txt", Entry: FileEntry("", int64(len(n)), nid, false)}}},
		{"a top-level folder removed", []Edit{{Path: "b/"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			applied, err := Apply(ctx, v.ID, c.edits, StoreRecords(st))
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range applied.Records {
				st[r.ID] = r.Data
			}
			res, err := FromBytes(applied.Changeset, st, Filter{})
			if err != nil {
				t.Fatal(err)
			}
			if res.View().ID != applied.ID {
				t.Errorf("resolves to %s, the view it makes %s", res.View().ID, applied.ID)
			}
			if res.RootID != applied.ID {
				t.Errorf("RootID %s, the view it makes %s", res.RootID, applied.ID)
			}
		})
	}
}
