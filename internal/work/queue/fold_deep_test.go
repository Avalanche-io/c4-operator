package queue

import (
	"context"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
	c4view "github.com/Avalanche-io/c4-operator/internal/view"
	"github.com/Avalanche-io/c4/c4m"
)

// The fold's check that parallel writes commute compares what each unit
// left at every file path, by its full path, as the view engine applied the
// unit's changeset to the output (effectsOf), never two one-level views.
// So a folder deep in the tree is never read as the line its parent
// carries. Core's c4m.Merge, which the check is pinned to for what
// commutes, takes a folder carried by reference (its line and C4 ID, no
// children listed) for an empty folder (core 1.0.28, found 2026-12-26):
// were the fold to compare such lines, two units writing different content
// two levels down would pass as commuting, and a file could be dropped.
// Here: different content at one path two levels down is refused, at an
// existing path and at a new one; different files in one deep folder
// commute, and the output keeps both and every file beside them.
func TestFoldComparesPathsTwoLevelsDown(t *testing.T) {
	ctx := context.Background()
	input := map[string]string{"in.txt": "input", "a/b/f.txt": "f", "a/b/g.txt": "g", "a/h.txt": "h"}
	for _, c := range []struct {
		name string
		a, b map[string]string
		path string // refused at; "" when the writes commute
	}{
		{"different content at an existing path", map[string]string{"a/b/f.txt": "from unit 0"}, map[string]string{"a/b/f.txt": "from unit 1"}, "a/b/f.txt"},
		{"different content at a new path", map[string]string{"a/b/new.txt": "from unit 0"}, map[string]string{"a/b/new.txt": "from unit 1"}, "a/b/new.txt"},
		{"different files in one deep folder", map[string]string{"a/b/x.txt": "x"}, map[string]string{"a/b/y.txt": "y"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, _ := foldStore(t)
			q := &Queue{}
			in := inputView(t, st, input)
			change := func(t *testing.T, st *storeurl.Sharded, files map[string]string) string {
				return unitChangeset(t, st, in, files)
			}
			o := newOutput()
			a, b := change(t, st, c.a), change(t, st, c.b)
			if err := q.fold(ctx, st, o, Fold{Unit: 0, Changeset: a, Record: "record-0"}); err != nil {
				t.Fatal(err)
			}
			first := o.view
			err := q.fold(ctx, st, o, Fold{Unit: 1, Changeset: b, Record: "record-1"})
			if c.path != "" {
				if err == nil {
					t.Fatalf("folded as commuting: the output holds %v", outputFilesOf(t, st, o.view))
				}
				if !strings.Contains(err.Error(), c.path) {
					t.Errorf("the refusal %q does not name %s", err, c.path)
				}
				if o.view != first {
					t.Errorf("the refused fold changed the output")
				}
				return
			}
			if err != nil {
				t.Fatalf("writes that commute were refused: %v", err)
			}
			got := outputFilesOf(t, st, o.view)
			want := map[string]c4.ID{"in.txt": idOf("input"), "a/b/f.txt": idOf("f"), "a/b/g.txt": idOf("g"), "a/h.txt": idOf("h"),
				"a/b/x.txt": idOf("x"), "a/b/y.txt": idOf("y")}
			for p, id := range want {
				if got[p] != id {
					t.Errorf("%s: the output holds %v, want %v (output %v)", p, got[p], id, got)
				}
			}
			if len(got) != len(want) {
				t.Errorf("the output holds %d files, want %d: %v", len(got), len(want), got)
			}
		})
	}
}

// A unit changeset that adds a whole folder by its C4 ID alone, its files
// not listed, still meets a parallel write under that folder: the fold's
// effects are the output's whole difference before and after (view.Diff),
// which reads the folder's listing by its C4 ID and adds every file under
// it, so the folder's files are effects like any other. Capture never
// writes such a changeset; this one is encoded by the library. Either
// order is refused.
func TestAFolderAddedByItsIDMeetsParallelWritesUnderIt(t *testing.T) {
	ctx := context.Background()
	for _, byIDFirst := range []bool{true, false} {
		name := "the folder by its ID first"
		if !byIDFirst {
			name = "the file first"
		}
		t.Run(name, func(t *testing.T) {
			st, _ := foldStore(t)
			q := &Queue{}
			in := inputView(t, st, map[string]string{"in.txt": "input"})
			// x/ holding f.txt, as a view the library made: its listing is stored.
			holder := inputView(t, st, map[string]string{"x/f.txt": "by its ID"})
			hv, err := c4view.Load(ctx, holder, c4view.StoreRecords(st), 4)
			if err != nil {
				t.Fatal(err)
			}
			// A patch holding x/'s own line alone, its listing not inlined,
			// encoded by the library (view.Apply would make x/ an empty
			// folder, never a folder by its C4 ID).
			line := *hv.Root.Dirs["x/"].Entry
			line.Depth = 0
			patch := c4m.NewManifest()
			patch.AddEntry(&line)
			data, err := c4view.EncodeChangeset(in, patch)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "f.txt") || !strings.Contains(string(data), line.C4ID.String()) {
				t.Fatalf("the changeset does not name x/ by its C4 ID alone:\n%s", data)
			}
			stored, err := st.PutBytes(ctx, data)
			if err != nil {
				t.Fatal(err)
			}
			byID := stored.String()
			file := unitChangeset(t, st, in, map[string]string{"x/f.txt": "by its path"})
			first, second := byID, file
			if !byIDFirst {
				first, second = file, byID
			}
			o := newOutput()
			if err := q.fold(ctx, st, o, Fold{Unit: 0, Changeset: first, Record: "record-0"}); err != nil {
				t.Fatal(err)
			}
			kept := o.view
			err = q.fold(ctx, st, o, Fold{Unit: 1, Changeset: second, Record: "record-1"})
			if err == nil {
				t.Fatalf("folded as commuting: the output holds %v", outputFilesOf(t, st, o.view))
			}
			t.Logf("refused: %v", err)
			if byIDFirst && !strings.Contains(err.Error(), "x/f.txt") {
				t.Errorf("the refusal does not name x/f.txt: %v", err)
			}
			if o.view != kept {
				t.Errorf("the refused fold changed the output")
			}
		})
	}
}
