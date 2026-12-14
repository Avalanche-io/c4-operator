package queue

import (
	"context"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
	c4view "github.com/Avalanche-io/c4-operator/internal/view"
)

// editsChangeset is unitChangeset for edits a test spells out itself (an
// executable file, say): the unit's changeset over input, stored, with
// every object and record it names.
func editsChangeset(t *testing.T, st *storeurl.Sharded, input c4.ID, files map[string]string, edits ...c4view.Edit) string {
	t.Helper()
	ctx := context.Background()
	if _, err := st.PutBytes(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, content := range files {
		if _, err := st.PutBytes(ctx, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	c4view.SortEdits(edits)
	a, err := c4view.Apply(ctx, input, edits, c4view.StoreRecords(st))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range a.Records {
		if _, err := st.PutBytes(ctx, r.Data); err != nil {
			t.Fatal(err)
		}
	}
	cs, err := st.PutBytes(ctx, a.Changeset)
	if err != nil {
		t.Fatal(err)
	}
	return cs.String()
}

// Two parallel units whose writes can't be applied in either order to the
// same result are a race, and a race is an incorrectly defined job (the
// maintainer, 2026-11-24): the second fold is refused, naming the path,
// both units and the changeset the refused unit made, and the output is as
// the first fold left it. The refused unit's work is kept: its changeset
// reads back from the store by the C4 ID the refusal names. Writes that
// commute are folded and reported as nothing.
func TestFoldRefusesParallelWritesThatDoNotCommute(t *testing.T) {
	ctx := context.Background()
	exec := func(name, content string) c4view.Edit {
		return c4view.Edit{Path: name, Entry: c4view.FileEntry(name, int64(len(content)), idOf(content), true)}
	}
	plain := func(name, content string) c4view.Edit {
		return c4view.Edit{Path: name, Entry: c4view.FileEntry(name, int64(len(content)), idOf(content), false)}
	}
	for _, c := range []struct {
		name  string
		input map[string]string
		a, b  func(t *testing.T, st *storeurl.Sharded, in c4.ID) string
		path  string
	}{
		{"different content at one path", map[string]string{"in.txt": "input"},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return unitChangeset(t, st, in, map[string]string{"out.txt": "from unit 0"})
			},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return unitChangeset(t, st, in, map[string]string{"out.txt": "from unit 1"})
			}, "out.txt"},
		{"the same bytes, another executable bit", map[string]string{"in.txt": "input"},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return editsChangeset(t, st, in, map[string]string{"run.sh": "echo"}, plain("run.sh", "echo"))
			},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return editsChangeset(t, st, in, map[string]string{"run.sh": "echo"}, exec("run.sh", "echo"))
			}, "run.sh"},
		{"a removal against a write", map[string]string{"in.txt": "input", "p.txt": "old"},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return unitChangeset(t, st, in, map[string]string{"own0.txt": "unit 0"}, "p.txt")
			},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return unitChangeset(t, st, in, map[string]string{"p.txt": "new"})
			}, "p.txt"},
		{"a folder removed against a new file under it", map[string]string{"in.txt": "input", "d/q.txt": "q"},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return unitChangeset(t, st, in, map[string]string{"own0.txt": "unit 0"}, "d/")
			},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return unitChangeset(t, st, in, map[string]string{"d/r.txt": "new under d"})
			}, "d/"},
		{"a file against a folder of its name", map[string]string{"in.txt": "input"},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return unitChangeset(t, st, in, map[string]string{"x": "a file"})
			},
			func(t *testing.T, st *storeurl.Sharded, in c4.ID) string {
				return unitChangeset(t, st, in, map[string]string{"x/y.txt": "in a folder"})
			}, "x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, _ := foldStore(t)
			q := &Queue{}
			in := inputView(t, st, c.input)
			o := newOutput()
			a, b := c.a(t, st, in), c.b(t, st, in)
			if err := q.fold(ctx, st, o, Fold{Unit: 0, Changeset: a, Record: "record-0"}); err != nil {
				t.Fatal(err)
			}
			first := o.view
			err := q.fold(ctx, st, o, Fold{Unit: 1, Changeset: b, Record: "record-1"})
			if err == nil {
				t.Fatalf("folded: the output holds %v", outputFilesOf(t, st, o.view))
			}
			for _, w := range []string{c.path, "unit 0", "unit 1", b, "record-1"} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the refusal %q does not name %q", err, w)
				}
			}
			if o.view != first {
				t.Errorf("the refused fold changed the output: %s, was %s", o.view, first)
			}
			id, perr := c4.Parse(b)
			if perr != nil {
				t.Fatal(perr)
			}
			if data, rerr := c4view.ReadObject(st, id); rerr != nil || len(data) == 0 {
				t.Errorf("the refused unit's changeset %s does not read back: %v", b, rerr)
			}
		})
	}
}

// Writes that commute are folded, and nothing is reported: the same bytes
// at one path, files beside each other in one folder, and a folder both
// make.
func TestFoldTakesParallelWritesThatCommute(t *testing.T) {
	ctx := context.Background()
	st, _ := foldStore(t)
	q := &Queue{}
	in := inputView(t, st, map[string]string{"in.txt": "input", "d/q.txt": "q"})
	o := newOutput()
	a := unitChangeset(t, st, in, map[string]string{"lib/shared.txt": "the same bytes", "d/a.txt": "a"})
	b := unitChangeset(t, st, in, map[string]string{"lib/shared.txt": "the same bytes", "d/b.txt": "b"})
	for i, cs := range []string{a, b} {
		if err := q.fold(ctx, st, o, Fold{Unit: i, Changeset: cs}); err != nil {
			t.Fatalf("unit %d: %v", i, err)
		}
	}
	files := outputFilesOf(t, st, o.view)
	for name, content := range map[string]string{"lib/shared.txt": "the same bytes", "d/a.txt": "a", "d/b.txt": "b", "d/q.txt": "q"} {
		if files[name] != idOf(content) {
			t.Errorf("%s is not in the output as written: %v", name, files)
		}
	}
	if len(o.conflicts) != 0 {
		t.Errorf("writes that commute are reported: %v", o.conflicts)
	}
}

// sequenced is o with every two units ordered, none parallel, as units one
// after another in the unit graph: a later fold's write is the next state.
// Tests of the fold's mechanics (a directory becoming a file, a rerun, a
// refold) use it; what parallel units may do is the tests above.
func sequenced(o *output) *output {
	o.parallel = func(a, b int) bool { return false }
	return o
}
