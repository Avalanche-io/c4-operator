package queue

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Avalanche-io/c4"
	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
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

// A restart forgets nothing: what each unit wrote is rebuilt from the fold
// log, so a parallel unit's conflicting fold after the restart is refused
// as it would have been before. The refusal is in the index, so the run
// seen again after a second restart is neither folded nor refused twice,
// and the refused unit's changeset is still named.
func TestARestartRemembersWhatEachUnitWrote(t *testing.T) {
	ctx := context.Background()
	st, _ := foldStore(t)
	q := &Queue{Now: time.Now, Stores: func(context.Context, string) (*storeurl.Sharded, error) { return st, nil }}
	in := inputView(t, st, map[string]string{"in.txt": "input"})
	m := &jobMem{out: newOutput(), failed: map[int]bool{}}
	if !q.foldChangeset(ctx, &view{key: "ns/job", project: "show", mem: m}, Fold{Unit: 0, Changeset: unitChangeset(t, st, in, map[string]string{"out.txt": "from unit 0"}), Run: "pod-0"}) {
		t.Fatal("the first fold waits")
	}
	if err := m.out.saveIndex(ctx, st, "ns/job"); err != nil {
		t.Fatal(err)
	}
	restart := func(o *output) *jobMem {
		return &jobMem{out: newOutput(), outLoad: o.id.String(), outView: o.view.String(), outIndex: o.index.String(), failed: map[int]bool{}}
	}
	m2 := restart(m.out)
	b := unitChangeset(t, st, in, map[string]string{"out.txt": "from unit 1"})
	refused := Fold{Unit: 1, Changeset: b, Record: "record-1", Run: "pod-1"}
	v2 := &view{key: "ns/job", project: "show", mem: m2}
	if !q.foldChangeset(ctx, v2, refused) {
		t.Fatalf("the second fold waits: %s", v2.foldWait)
	}
	if !m2.out.refusedFold(refused) || !m2.failed[1] || m2.out.view != m.out.view {
		t.Fatalf("after a restart the conflicting fold was not refused: refused %v, failed %v, output %s, was %s", m2.out.refusedFold(refused), m2.failed[1], m2.out.view, m.out.view)
	}
	if err := m2.out.saveIndex(ctx, st, "ns/job"); err != nil {
		t.Fatal(err)
	}
	m3 := restart(m2.out)
	v3 := &view{key: "ns/job", project: "show", mem: m3}
	if !q.foldChangeset(ctx, v3, refused) {
		t.Fatalf("the refused run seen again waits: %s", v3.foldWait)
	}
	if len(m3.out.refused) != 1 || len(m3.out.folds) != 1 || !strings.Contains(strings.Join(m3.out.conflicts, "\n"), b) {
		t.Errorf("after a second restart: %d refused, %d folds, conflicts %q", len(m3.out.refused), len(m3.out.folds), m3.out.conflicts)
	}
}

// Through the manager: two parallel units of a graph job write one path
// differently. The second to fold is refused, failed and not retried; the
// job fails; its status names both units, the path and the refused unit's
// changeset, which reads back from the store; and the output holds the
// first unit's write.
func TestAJobWhoseParallelUnitsConflictFails(t *testing.T) {
	ns, q, now, st := graphFarm(t)
	ctx := context.Background()
	if err := k8s.Create(ctx, job(ns, "race", "graph", "cpu-"+ns, nil, now.Add(8*time.Hour))); err != nil {
		t.Fatal(err)
	}
	tick(t, q)
	doc := putDoc(t, st, `{"version": 1, "units": [{"name": "a"}, {"name": "b"}]}`)
	finishUnit(t, now, ns, "race", 0, map[string]string{c4v1.AnnotationOutputExpand: doc})
	tick(t, q)
	csA := unitChangeset(t, st, c4view.EmptyID(), map[string]string{"out.txt": "from a"})
	csB := unitChangeset(t, st, c4view.EmptyID(), map[string]string{"out.txt": "from b"})
	finishUnit(t, now, ns, "race", 1, map[string]string{c4v1.AnnotationOutputChangeset: csA})
	tick(t, q)
	finishUnit(t, now, ns, "race", 2, map[string]string{c4v1.AnnotationOutputChangeset: csB})
	tick(t, q)
	tick(t, q)
	got := get(t, ns, "race")
	if got.Status.Phase != "Failed" {
		t.Errorf("the job is %s, want Failed: units %+v", got.Status.Phase, got.Status.Units)
	}
	if got.Status.Units.Failed != 1 || got.Status.Units.Succeeded != 2 {
		t.Errorf("units: %+v, want the refused one failed and the generator and the other succeeded", got.Status.Units)
	}
	if got.Status.Output == nil || got.Status.Output.Changesets != 1 {
		t.Fatalf("output: %+v", got.Status.Output)
	}
	said := strings.Join(got.Status.Output.Conflicts, "\n")
	for _, w := range []string{"out.txt", "units 1 and 2", csB} {
		if !strings.Contains(said, w) {
			t.Errorf("the job's conflicts do not name %q: %q", w, said)
		}
	}
	found := false
	for _, c := range got.Status.Causes {
		found = found || c.Kind == "conflict" && strings.Contains(c.Title, "out.txt")
	}
	if !found {
		t.Errorf("no conflict among the job's causes: %+v", got.Status.Causes)
	}
	out, _ := c4.Parse(got.Status.Output.View)
	if files := outputFilesOf(t, st, out); files["out.txt"] != idOf("from a") {
		t.Errorf("the output does not hold the first unit's write: %v", files)
	}
	id, _ := c4.Parse(csB)
	if data, err := c4view.ReadObject(st, id); err != nil || len(data) == 0 {
		t.Errorf("the refused unit's changeset does not read back: %v", err)
	}
}

// removedIt is stored: every fold's Effects in a job's index hold it, and
// the check tells a stored removal from a write by it. A new wording would
// read every removal already stored as a write.
func TestTheStoredRemovalWordDoesNotChange(t *testing.T) {
	if removedIt != "removed it" {
		t.Fatalf("removedIt is %q: it is stored in every fold's effects and must stay %q, or every stored removal reads as a write", removedIt, "removed it")
	}
}
