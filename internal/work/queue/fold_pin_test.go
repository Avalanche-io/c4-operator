package queue

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"

	"github.com/Avalanche-io/c4-operator/internal/storeurl"
	c4view "github.com/Avalanche-io/c4-operator/internal/view"
)

// The fold's rule for parallel units is pinned to core's three-way merge:
// for generated pairs of units over a generated base, the fold refuses one
// of them exactly when c4m.Merge reports a conflict between their results,
// or one of the two cases the fold adds holds, computed here from the
// trees alone. And it answers the same in both orders, since a check whose
// answer depends on which unit folded first would itself be a race, and
// the same after a restart between the two folds, the first unit's effects
// read back from the stored index. When either added case is ruled on for
// core's merge, one line here changes.
func TestTheFoldsConflictsAreTheMergesPlusTwo(t *testing.T) {
	rng := rand.New(rand.NewPCG(14, 12))
	files := []string{"a", "b", "d/p", "d/q", "e/r", "x", "x/y"}
	contents := []string{"1", "2", "3"}
	cases, conflicts := 0, 0
	for i := 0; i < 200; i++ {
		st, _ := foldStore(t)
		base := map[string]string{}
		for _, f := range []string{"a", "d/p", "d/q", "e/r"} {
			if rng.IntN(3) > 0 {
				base[f] = contents[rng.IntN(2)]
			}
		}
		if len(base) == 0 {
			base["a"] = "1"
		}
		in := inputView(t, st, base)
		unit := func() ([]c4view.Edit, map[string]string) {
			var edits []c4view.Edit
			put := map[string]string{}
			for n := 1 + rng.IntN(3); n > 0; n-- {
				switch rng.IntN(5) {
				case 0, 1, 2:
					f := files[rng.IntN(len(files))]
					c := contents[rng.IntN(len(contents))]
					put[f] = c
					edits = append(edits, c4view.Edit{Path: f, Entry: c4view.FileEntry(f[strings.LastIndex(f, "/")+1:], int64(len(c)), idOf(c), rng.IntN(4) == 0)})
				case 3:
					edits = append(edits, c4view.Edit{Path: files[rng.IntN(5)]})
				default:
					edits = append(edits, c4view.Edit{Path: []string{"d/", "e/"}[rng.IntN(2)]})
				}
			}
			return edits, put
		}
		ea, pa := unit()
		eb, pb := unit()
		va, csA, okA := tryApply(t, st, in, ea, pa)
		vb, csB, okB := tryApply(t, st, in, eb, pb)
		if !okA || !okB || va == in || vb == in {
			continue // an edit list Apply refuses, or a unit that changed nothing
		}
		cases++
		want, why := expectConflict(t, st, in, va, vb)
		ab, sab := foldsConflict(t, st, csA, csB, false)
		ba, sba := foldsConflict(t, st, csB, csA, false)
		if rab, _ := foldsConflict(t, st, csA, csB, true); rab != ab {
			t.Errorf("case %d: a restart between the folds changes the answer: %v, without it %v\n%s", i, rab, ab, describe(t, st, in, va, vb))
		}
		if ab != ba {
			t.Errorf("case %d: the answer depends on the order: A then B %v, B then A %v\n%s\n  A then B: %s\n  B then A: %s", i, ab, ba, describe(t, st, in, va, vb), sab, sba)
			continue
		}
		if ab != want {
			t.Errorf("case %d: the fold says %v, the merge plus the two cases %v (%s)\n%s\n  refusal: %s", i, ab, want, why, describe(t, st, in, va, vb), sab)
		}
		if want {
			conflicts++
		}
	}
	t.Logf("%d cases, %d of them conflicts", cases, conflicts)
	if cases < 140 || conflicts < 30 || conflicts > cases-30 {
		t.Fatalf("the generator gave %d cases, %d of them conflicts: too few of one kind to pin anything", cases, conflicts)
	}
}

// tryApply applies a unit's edits to the base and stores what it names,
// reporting false for an edit list Apply refuses.
func tryApply(t *testing.T, st *storeurl.Sharded, in c4.ID, edits []c4view.Edit, put map[string]string) (c4.ID, string, bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.PutBytes(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, c := range put {
		if _, err := st.PutBytes(ctx, []byte(c)); err != nil {
			t.Fatal(err)
		}
	}
	c4view.SortEdits(edits)
	a, err := c4view.Apply(ctx, in, edits, c4view.StoreRecords(st))
	if err != nil || len(a.Changeset) == 0 {
		return in, "", false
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
	return a.ID, cs.String(), true
}

// foldsConflict folds the first changeset as unit 0, then the second as
// unit 1, parallel, and reports whether the second was refused, and why.
// With restart, the output between the two is stored and loaded again,
// what the first unit wrote rebuilt from the index alone.
func foldsConflict(t *testing.T, st *storeurl.Sharded, first, second string, restart bool) (bool, string) {
	t.Helper()
	ctx := context.Background()
	q := &Queue{}
	o := newOutput()
	if err := q.fold(ctx, st, o, Fold{Unit: 0, Changeset: first}); err != nil {
		t.Fatalf("the first fold: %v", err)
	}
	if restart {
		if err := o.saveIndex(ctx, st, "ns/job"); err != nil {
			t.Fatal(err)
		}
		re := restored(t, st, o)
		if _, err := re.loadIndex(ctx, st, o.index.String(), "ns/job", nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		re.replayEffects(nil)
		o = re
	}
	err := q.fold(ctx, st, o, Fold{Unit: 1, Changeset: second})
	var fc *foldConflict
	if err != nil && !errors.As(err, &fc) {
		t.Fatalf("the second fold failed otherwise: %v", err)
	}
	if fc == nil {
		return false, ""
	}
	return true, fc.Error()
}

// tree is a view as a c4m manifest, the form core's merge takes.
func tree(t *testing.T, st *storeurl.Sharded, id c4.ID) *c4m.Manifest {
	t.Helper()
	v, err := c4view.Load(context.Background(), id, c4view.StoreRecords(st), 4)
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	m, err := c4m.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// expectConflict is the rule as stated: core's merge reports a conflict,
// or one of the two cases the fold adds holds, each read from the three
// trees.
func expectConflict(t *testing.T, st *storeurl.Sharded, base, a, b c4.ID) (bool, string) {
	t.Helper()
	mb, ma, mbb := tree(t, st, base), tree(t, st, a), tree(t, st, b)
	if _, cs, err := c4m.Merge(mb, ma, mbb); err != nil {
		t.Fatal(err)
	} else if len(cs) > 0 {
		return true, "the merge: " + cs[0].Path
	}
	pb, pa, pbb := c4m.EntryPaths(mb.Entries), c4m.EntryPaths(ma.Entries), c4m.EntryPaths(mbb.Entries)
	same := func(e, o *c4m.Entry) bool {
		if e == nil || o == nil {
			return e == o
		}
		return e.C4ID == o.C4ID && c4view.IsExec(e) == c4view.IsExec(o)
	}
	changed := func(side map[string]*c4m.Entry, p string) bool {
		e := side[p]
		return e != nil && !same(e, pb[p])
	}
	// Added case 1: both changed one file (its bytes, its executable bit,
	// or removing it) and left it differently, where the difference is one
	// the merge does not see because it compares content alone.
	files := map[string]bool{}
	for _, m := range []map[string]*c4m.Entry{pb, pa, pbb} {
		for p, e := range m {
			if !e.IsDir() {
				files[p] = true
			}
		}
	}
	for p := range files {
		ea, eb, eo := pa[p], pbb[p], pb[p]
		if !same(ea, eo) && !same(eb, eo) && !same(ea, eb) {
			return true, "the executable bit at " + p
		}
	}
	// Added case 2: one side removed (or replaced) a folder the base had,
	// and the other wrote under it.
	removedUnderWrite := func(rm, wr map[string]*c4m.Entry) (string, bool) {
		for d, e := range pb {
			if !e.IsDir() || rm[d] != nil {
				continue
			}
			for p := range wr {
				if strings.HasPrefix(p, d) && p != d && !strings.HasSuffix(p, "/") && changed(wr, p) {
					return d + " removed, " + p + " written", true
				}
			}
		}
		return "", false
	}
	if w, ok := removedUnderWrite(pa, pbb); ok {
		return true, w
	}
	if w, ok := removedUnderWrite(pbb, pa); ok {
		return true, w
	}
	return false, "none"
}

func describe(t *testing.T, st *storeurl.Sharded, base, a, b c4.ID) string {
	t.Helper()
	show := func(id c4.ID) string {
		var lines []string
		for p, e := range c4m.EntryPaths(tree(t, st, id).Entries) {
			if e.IsDir() {
				continue
			}
			x := ""
			if c4view.IsExec(e) {
				x = " x"
			}
			lines = append(lines, fmt.Sprintf("%s=%s%s", p, e.C4ID.String()[:6], x))
		}
		sort.Strings(lines)
		return strings.Join(lines, " ")
	}
	return fmt.Sprintf("  base: %s\n  A:    %s\n  B:    %s", show(base), show(a), show(b))
}
