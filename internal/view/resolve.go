package view

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"
)

// Store is the read side of a content store.
type Store interface {
	Open(id c4.ID) (io.ReadCloser, error)
}

// ErrIncomplete reports a description that cannot be materialized.
var ErrIncomplete = errors.New("description is incomplete")

// MaxChain bounds how deep external base references may nest (a changeset
// whose parent is a changeset whose parent is...). Chains themselves are
// not bounded; long ones are re-based.
const MaxChain = 4096

// KeepLevels is how many of a chain's most recent views a resolution keeps
// as stacking candidates.
const KeepLevels = 16

// Resolved is a resolved source.
type Resolved struct {
	// SourceID is the ID of the description itself: the c4m text, the
	// stored record, or the changeset.
	SourceID c4.ID
	// RootID is the description's C4 ID: the ID of its root listing, each
	// top-level line as stated (for a changeset, the state it resolves to).
	// It is what `c4 id -q` reports except where a top-level directory's
	// line is stale or null and its listed children would derive it; see
	// descriptionID.
	RootID c4.ID
	// Chain holds the most recent views of the changeset chain (at most
	// KeepLevels), base first. The last one is what pods see. A plain
	// description has one.
	Chain []*View
	// Levels counts every view of the chain, including those not kept.
	Levels int
}

// View returns the view pods see.
func (r *Resolved) View() *View { return r.Chain[len(r.Chain)-1] }

// FromBytes resolves description bytes, such as a ConfigMap value.
func FromBytes(data []byte, st Store, f Filter) (*Resolved, error) {
	r := newResolver(st, f)
	levels, err := r.resolveData(data, 0)
	if err != nil {
		return nil, err
	}
	res, err := r.finish(levels)
	if err != nil {
		return nil, err
	}
	res.SourceID = c4.Identify(bytes.NewReader(data))
	return res, nil
}

// FromID resolves a description stored under id: a c4m file, a record
// (a view ID or a `c4 id -s` snapshot ID), or a changeset.
func FromID(id c4.ID, st Store, f Filter) (*Resolved, error) {
	if st == nil {
		return nil, fmt.Errorf("resolving %s needs a store", id)
	}
	r := newResolver(st, f)
	levels, err := r.resolveID(id, 0)
	if err != nil {
		return nil, err
	}
	res, err := r.finish(levels)
	if err != nil {
		return nil, err
	}
	res.SourceID = id
	return res, nil
}

// ReadObject reads a whole (small) object and checks it: bytes that are not
// id's are not present (ErrNotItsID, which is also ErrIncomplete,
// storeurl.ErrNotFound and fs.ErrNotExist), told to OnMismatch, and never
// returned. The operator's readers of a stored object by its ID go through
// it; the farm book's and the people's index's own reads hash for
// themselves.
func ReadObject(st Store, id c4.ID) ([]byte, error) { return readObject(st, id, -1) }

// ReadObjectAtMost is ReadObject for an object that must be no larger than
// limit bytes: a larger one is refused, read no further than limit+1. A
// size a description states is not what it bounds; the bytes are.
func ReadObjectAtMost(st Store, id c4.ID, limit int64) ([]byte, error) {
	return readObject(st, id, limit)
}

func readObject(st Store, id c4.ID, limit int64) ([]byte, error) {
	rc, err := st.Open(id)
	if err != nil {
		return nil, fmt.Errorf("%s not in store: %w", id, err)
	}
	defer rc.Close()
	var r io.Reader = rc
	if limit >= 0 {
		r = io.LimitReader(rc, limit+1)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", id, err)
	}
	if limit >= 0 && int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is over %d bytes", id, limit)
	}
	if got := c4.Identify(bytes.NewReader(data)); got != id {
		return nil, mismatch(st, id, got, data)
	}
	return data, nil
}

// item is one flattened entry of a description, as recorded.
type item struct {
	path        string // relative; directories end in "/"
	entry       *c4m.Entry
	isDir       bool
	hasChildren bool // a directory whose children follow in the same block
}

type resolver struct {
	st   Store
	f    Filter
	seen map[c4.ID]bool // descriptions on the current resolution path
	// seal is the bare ID that ended the description being resolved, when
	// it is a changeset or chain in the old form (splitSeal).
	seal c4.ID
	// desc is the root listing of the level last resolved, as written: the
	// top-level lines of a c4m or record as decoded, or of a changeset
	// applied over its parent's with the library's ApplyPatch. RootID reads
	// nothing below the top level, so nothing below it is kept, and each
	// level costs its own lines, not the chain's.
	desc *c4m.Manifest
}

func newResolver(st Store, f Filter) *resolver {
	return &resolver{st: st, f: f, seen: map[c4.ID]bool{}}
}

func (r *resolver) finish(levels [][]item) (*Resolved, error) {
	res := &Resolved{Levels: len(levels)}
	kept := levels
	if len(kept) > KeepLevels {
		kept = kept[len(kept)-KeepLevels:]
	}
	for _, lv := range kept {
		root, err := buildNode(lv, r.f)
		if err != nil {
			return nil, err
		}
		res.Chain = append(res.Chain, FromNode(root))
	}
	res.RootID = descriptionID(r.desc)
	// A changeset or chain in the old form ends with the ID of what it
	// resolves to, and two writers wrote that line. This system's wrote
	// the view's ID. The c4 CLI's diff (through 1.0.24) wrote the ID of
	// the description as recorded, with its dates and modes, which is
	// RootID. Either is checked: the description's ID always, the view's
	// when the resolution is whole (under a filter the view is partial
	// and its ID is another, so the line is only dropped).
	if !r.seal.IsNil() && r.seal != res.RootID {
		if got := res.View().ID; r.f.All() && got != r.seal {
			return nil, fmt.Errorf("the description ends with %s; it resolves to the view %s and the description %s", r.seal, got, res.RootID)
		}
	}
	return res, nil
}

// buildNode applies the filter and builds the projected tree.
func buildNode(items []item, f Filter) (*Node, error) {
	root := NewNode("")
	seen := make(map[string]bool, len(items))
	for _, it := range items {
		if seen[it.path] {
			return nil, fmt.Errorf("path %s appears twice in the description", it.path)
		}
		seen[it.path] = true
		if !f.Includes(it.path) {
			continue
		}
		if it.isDir {
			root.Dir(it.path)
			continue
		}
		dir, name := SplitPath(it.path)
		e := Project(it.entry)
		e.Name = name
		e.Depth = 0
		if !IsLink(e) && e.C4ID.IsNil() {
			return nil, fmt.Errorf("%w: %s has no content ID", ErrIncomplete, it.path)
		}
		root.Dir(dir).Files[name] = e
	}
	return root, nil
}

// topLevel is a copy of m's top-level entries alone.
func topLevel(m *c4m.Manifest) *c4m.Manifest {
	out := c4m.NewManifest()
	for _, e := range m.Entries {
		if e.Depth == 0 {
			cp := *e
			out.AddEntry(&cp)
		}
	}
	return out
}

// descriptionID is a description's C4 ID: the library's C4 ID of its root
// listing alone, each top-level line as the description states it. With
// the children dropped, a top-level directory known only by its ID keeps a
// null size, but for the empty listing's ID, which says it is empty, size
// 0; and a listing the library refuses has the nil ID.
//
// It equals what `c4 id -q` reports except where a top-level line is
// stale, or null where its listed children would derive it: c4's
// normaliser re-derives every directory whose children are listed, and a
// changeset deepens a directory its base knows only by its ID with a
// partial listing (view.Apply restates a changed directory with its new
// size and ID and lists only the changed child), which the normaliser
// would wrongly take as whole. So it is not ComputeC4ID over the whole
// description, which derives such a size. Until c4 rules that a partial
// listing keeps a stated size and ID and nulls an unstated one, the line
// is kept as recorded, which is right for every changeset this system
// writes.
func descriptionID(m *c4m.Manifest) c4.ID {
	return topLevel(m).ComputeC4ID()
}

func (r *resolver) resolveID(id c4.ID, depth int) ([][]item, error) {
	if r.seen[id] {
		return nil, fmt.Errorf("description cycle at %s", id)
	}
	if id == emptyID {
		r.desc = c4m.NewManifest()
		return [][]item{nil}, nil
	}
	data, err := ReadObject(r.st, id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIncomplete, err)
	}
	r.seen[id] = true
	defer delete(r.seen, id)
	return r.resolveData(data, depth)
}

// resolveData returns the chain of item sets a description resolves to,
// base first.
func (r *resolver) resolveData(data []byte, depth int) ([][]item, error) {
	// A changeset or chain stored before 2026-11-09 ends with the bare ID
	// of the view it resolves to, which the c4m library refuses. It is a
	// stored object named by ID in signed records, so it is still read,
	// without that line.
	data, seal := splitSeal(data)
	if depth == 0 {
		r.seal = seal
	}
	// A chain of several sections from an external base resolves to one
	// view per section.
	if sections, err := c4m.DecodePatchChain(bytes.NewReader(data)); err == nil && len(sections) > 1 && !sections[0].BaseID.IsNil() {
		return r.resolveSections(sections, depth)
	}
	m, err := c4m.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return nil, fmt.Errorf("parse c4m: %w", err)
	}
	if m.Base.IsNil() {
		var items []item
		if err := r.walk(m, "", true, &items); err != nil {
			return nil, err
		}
		r.desc = topLevel(m)
		return [][]item{items}, nil
	}
	if depth >= MaxChain {
		return nil, fmt.Errorf("changeset chain deeper than %d", MaxChain)
	}
	if r.st == nil {
		return nil, fmt.Errorf("%w: changeset over %s and no store is configured", ErrIncomplete, m.Base)
	}
	chain, err := r.resolveID(m.Base, depth+1)
	if err != nil {
		return nil, fmt.Errorf("parent %s: %w", m.Base, err)
	}
	top, err := r.applyPatch(chain[len(chain)-1], m)
	if err != nil {
		return nil, err
	}
	r.desc = topLevel(c4m.ApplyPatch(r.desc, topLevelPatch(r.desc, m)))
	return append(chain, top), nil
}

// resolveSections resolves a chain section by section from its external
// base. Every section after the first names the state the sections before
// it make, and that name is checked (checkpoint) against the description
// they resolve to, its dates and modes as written: a chain this system
// writes names views, whose description is the view, and one the c4 tools
// write names its descriptions. A section that names another state is a
// patch made for something else, and the chain is not resolved: nothing
// from the sections before it is returned.
func (r *resolver) resolveSections(sections []*c4m.PatchSection, depth int) ([][]item, error) {
	if depth >= MaxChain {
		return nil, fmt.Errorf("base references nest deeper than %d", MaxChain)
	}
	if r.st == nil {
		return nil, fmt.Errorf("%w: chain over %s and no store is configured", ErrIncomplete, sections[0].BaseID)
	}
	levels, err := r.resolveID(sections[0].BaseID, depth+1)
	if err != nil {
		return nil, fmt.Errorf("chain base %s: %w", sections[0].BaseID, err)
	}
	for i, sec := range sections {
		if i > 0 {
			if err := checkpoint(i, descriptionID(r.desc), sec.BaseID); err != nil {
				return nil, err
			}
		}
		patch := &c4m.Manifest{Version: "1.0", Entries: sec.Entries}
		top, err := r.applyPatch(levels[len(levels)-1], patch)
		if err != nil {
			return nil, err
		}
		levels = append(levels, top)
		r.desc = topLevel(c4m.ApplyPatch(r.desc, topLevelPatch(r.desc, patch)))
	}
	return levels, nil
}

// topLevelPatch is what patch says about the description's own lines,
// its top level, which is all the description holds: each folder there is
// carried by its C4 ID, its listing a separate object. c4 from 1.0.28
// refuses to apply a section that changes something under a folder carried
// by reference (it would take the section's entries for the folder's
// whole content), so the description is never given them:
//
//   - each top-level line is kept without what the section lists under it;
//   - a top-level folder line repeated byte for byte, with children under
//     it, is skipped: it says nothing new about the top level (what such a
//     line's values mean for the folder beneath is not decided here, and
//     the description has no children to decide it with);
//   - a top-level folder line that carries the empty listing's C4 ID, lists
//     no children, and falls on a folder desc holds with another C4 ID is
//     skipped: such a line says only that the folder exists, and both
//     readers keep what the folder holds (applyPatch here; ApplyPatch,
//     chain.go), so the description keeps the line that describes it, and
//     its C4 ID never names the folder empty while the view holds its files.
//
// A folder below the top is the description's only through its parent's
// line, as the patch states it. The result names no base: the base a
// changeset names is an object the resolver has already read by its C4 ID
// (a view, or for an older changeset another changeset), not this
// description, and c4 from 1.0.28 applies a patch that names a base only to
// that state.
func topLevelPatch(desc, patch *c4m.Manifest) *c4m.Manifest {
	held := map[string]*c4m.Entry{}
	for _, e := range desc.Entries {
		if e.Depth == 0 && e.IsDir() {
			held[e.Name] = e
		}
	}
	out := patch.Copy()
	out.Base = c4.ID{}
	kept := out.Entries[:0]
	for i, e := range out.Entries {
		if e.Depth != 0 {
			continue
		}
		listed := i+1 < len(out.Entries) && out.Entries[i+1].Depth > e.Depth
		h, ok := held[e.Name]
		if ok && e.IsDir() && listed && e.Canonical() == h.Canonical() {
			continue
		}
		if ok && e.IsDir() && !listed && e.C4ID == emptyID && h.C4ID != emptyID {
			continue
		}
		kept = append(kept, e)
	}
	out.Entries = kept
	return out
}

// walk flattens m (entries in filesystem-walk order) under prefix. With
// expand, directories known only by ID are fetched as records when the
// filter can reach them.
func (r *resolver) walk(m *c4m.Manifest, prefix string, expand bool, out *[]item) error {
	entries := m.Entries
	var stack []string
	for i, e := range entries {
		if e.Depth > len(stack) {
			return fmt.Errorf("malformed c4m: %q at depth %d has no parent directory", e.Name, e.Depth)
		}
		stack = stack[:e.Depth]
		parent := prefix + strings.Join(stack, "")
		if err := CheckName(e.Name); err != nil {
			return fmt.Errorf("%s%s: %w", parent, e.Name, err)
		}

		if e.IsSequence {
			if err := r.expandSequence(m, e, parent, out); err != nil {
				return err
			}
			continue
		}

		if !e.IsDir() {
			*out = append(*out, item{path: parent + e.Name, entry: e})
			continue
		}

		dirName := strings.TrimSuffix(e.Name, "/") + "/"
		p := parent + dirName
		hasChildren := i+1 < len(entries) && entries[i+1].Depth > e.Depth
		*out = append(*out, item{path: p, entry: e, isDir: true, hasChildren: hasChildren})
		stack = append(stack, dirName)

		if !expand || hasChildren || e.C4ID.IsNil() || e.C4ID == emptyID || !r.f.MayContain(p) {
			continue
		}
		if err := r.expandRecord(e.C4ID, p, out); err != nil {
			return err
		}
	}
	return nil
}

// expandRecord fetches the listing of a directory known only by ID.
func (r *resolver) expandRecord(id c4.ID, dir string, out *[]item) error {
	if r.st == nil {
		return fmt.Errorf("%w: directory %s is described only by ID %s and no store is configured", ErrIncomplete, dir, id)
	}
	if r.seen[id] {
		return fmt.Errorf("directory record cycle at %s (%s)", dir, id)
	}
	data, err := ReadObject(r.st, id)
	if err != nil {
		return fmt.Errorf("%w: directory %s: %v", ErrIncomplete, dir, err)
	}
	sub, err := decodeListing(data)
	if errors.Is(err, ErrNotAListing) {
		return fmt.Errorf("the folder %s names %s, which is %w", dir, id, err)
	}
	if err != nil {
		return fmt.Errorf("directory %s (%s): %w", dir, id, err)
	}
	r.seen[id] = true
	defer delete(r.seen, id)
	return r.walk(sub, dir, true, out)
}

// applyPatch folds a changeset block over its parent's items with c4m
// patch semantics, matched by path (as c4m.ApplyPatch): an entry
// identical to the parent's, with no children under it, removes that
// path and everything below it; a differing entry replaces the parent's;
// a new path is added. It works on sparse parents: only paths the filter
// reached are present, and patch entries elsewhere are kept as given.
func (r *resolver) applyPatch(parent []item, block *c4m.Manifest) ([]item, error) {
	var patch []item
	if err := r.walk(block, "", false, &patch); err != nil {
		return nil, err
	}
	byPath := make(map[string]item, len(parent)+len(patch))
	for _, it := range parent {
		byPath[it.path] = it
	}
	removeUnder := func(dir string) {
		for p := range byPath {
			if p != dir && strings.HasPrefix(p, dir) {
				delete(byPath, p)
			}
		}
	}

	// Removals first: an entry identical to the parent's at the same path,
	// with nothing under it. Doing them first keeps a type change (file
	// "a" replacing directory "a/") independent of entry order.
	rest := patch[:0:0]
	for _, p := range patch {
		old, ok := byPath[p.path]
		if !ok || p.hasChildren || !entriesIdentical(old.entry, p.entry) {
			rest = append(rest, p)
			continue
		}
		delete(byPath, old.path)
		if old.isDir {
			removeUnder(old.path)
		}
	}

	// A folder line the section adds or changes, with children under it
	// and a C4 ID, states the folder the section leaves: checked once the
	// section is applied (checkFolderLine). A line restated byte for byte
	// stands as stated, and a null C4 ID states nothing.
	var restated []item
	for _, p := range rest {
		old, exists := lookup(byPath, p.path)
		if p.isDir && p.hasChildren && !p.entry.C4ID.IsNil() && (!exists || !entriesIdentical(old.entry, p.entry)) {
			restated = append(restated, p)
		}
		switch {
		case !exists:
			byPath[p.path] = p
			if !p.isDir || p.hasChildren || p.entry.C4ID.IsNil() || p.entry.C4ID == emptyID || !r.f.MayContain(p.path) {
				continue
			}
			var sub []item
			if err := r.expandRecord(p.entry.C4ID, p.path, &sub); err != nil {
				return nil, err
			}
			for _, s := range sub {
				byPath[s.path] = s
			}
		case !p.hasChildren && entriesIdentical(old.entry, p.entry):
			delete(byPath, old.path)
			if old.isDir {
				removeUnder(old.path)
			}
		default:
			if old.path != p.path {
				// A file and a directory of one name: the removals above
				// did not take the old one out, so the result would hold
				// both. ApplyPatch refuses it alike (chain.go,
				// fileAndDirectory).
				return nil, fileAndDirectory(p.path)
			}
			if p.isDir && !p.hasChildren && !p.entry.C4ID.IsNil() && p.entry.C4ID != emptyID && p.entry.C4ID != old.entry.C4ID {
				// A directory restated by a different C4 ID alone: refused
				// as ApplyPatch refuses it (chain.go, byIDOverDirectory).
				// Kept, its old contents would sit under a line naming
				// others, and the description's C4 ID would claim them.
				return nil, byIDOverDirectory(p.path)
			}
			byPath[p.path] = p
		}
	}

	out := make([]item, 0, len(byPath))
	for _, it := range byPath {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	// Under a filter the items are sparse, and a folder's listing can't be
	// read from them: the check runs where the resolve holds the whole
	// tree. A Materialization's source is resolved whole for its grant
	// before it is resolved for the mount (grantIDs), so the check is made.
	if r.f.All() {
		if err := checkRestatedItems(out, restated); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// checkRestatedItems checks each folder line in dirs against what items,
// a resolved state, hold under it: the C4 ID of its one-level listing as
// written, and the size PropagateMetadata gives its subtree.
func checkRestatedItems(items, dirs []item) error {
	if len(dirs) == 0 {
		return nil
	}
	children := map[string][]item{}
	for _, it := range items {
		parent := parentPath(it.path)
		children[parent] = append(children[parent], it)
	}
	for _, d := range dirs {
		listing := c4m.NewManifest()
		for _, c := range children[d.path] {
			e := *c.entry
			e.Depth = 0
			listing.AddEntry(&e)
		}
		size := int64(-1)
		if d.entry.Size >= 0 {
			sub := []*c4m.Entry{}
			self := *d.entry
			self.Depth, self.Size = 0, -1
			sub = append(sub, &self)
			var walk func(dir string, depth int)
			walk = func(dir string, depth int) {
				for _, c := range children[dir] {
					e := *c.entry
					e.Depth = depth
					sub = append(sub, &e)
					if c.isDir {
						walk(c.path, depth+1)
					}
				}
			}
			walk(d.path, 1)
			c4m.PropagateMetadata(sub)
			size = sub[0].Size
		}
		if err := checkFolderLine(d.path, d.entry, size, listing.ComputeC4ID()); err != nil {
			return err
		}
	}
	return nil
}

// parentPath is the folder a relative path sits in ("" for the root):
// "sub/new.txt" and "sub/deep/" are in "sub/".
func parentPath(p string) string {
	p = strings.TrimSuffix(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i+1]
	}
	return ""
}

// lookup finds the parent's item at a path as a file or a directory.
func lookup(m map[string]item, p string) (item, bool) {
	if it, ok := m[p]; ok {
		return it, true
	}
	alt := strings.TrimSuffix(p, "/")
	if alt == p {
		alt = p + "/"
	}
	it, ok := m[alt]
	return it, ok
}

// entriesIdentical reports whether a patch entry, as written, restates the
// entry its base records at that path exactly, which with no children under
// it removes the path. c4m SPECIFICATION.md, "Patch Entry Semantics": "'All
// fields identical' means: same name, mode, timestamp, size, C4 ID, and
// target. This enables removal by restating an entry exactly — there is no
// separate delete syntax." Any field that differs makes the entry a write,
// whatever a view's projection later does with that field. Both patch
// readers (the resolver's, and ApplyPatch over a view's records) use it.
func entriesIdentical(a, b *c4m.Entry) bool {
	return strings.TrimSuffix(a.Name, "/") == strings.TrimSuffix(b.Name, "/") &&
		a.Mode == b.Mode &&
		a.Timestamp.Equal(b.Timestamp) &&
		a.Size == b.Size &&
		a.C4ID == b.C4ID &&
		a.Target == b.Target &&
		a.HardLink == b.HardLink &&
		a.FlowDirection == b.FlowDirection &&
		a.FlowTarget == b.FlowTarget
}

// expandSequence turns frame.[0001-0100].exr into its member files using
// the ID list carried inline (range data) or stored under the entry's ID.
func (r *resolver) expandSequence(m *c4m.Manifest, e *c4m.Entry, parent string, out *[]item) error {
	seq, err := c4m.ParseSequence(e.Name)
	if err != nil {
		return fmt.Errorf("%s%s: %w", parent, e.Name, err)
	}
	names := seq.Expand()
	var list string
	switch data, ok := m.RangeData[e.C4ID]; {
	case ok:
		list = data
	case r.st != nil && !e.C4ID.IsNil():
		b, err := ReadObject(r.st, e.C4ID)
		if err != nil {
			return fmt.Errorf("%w: sequence %s%s: %v", ErrIncomplete, parent, e.Name, err)
		}
		list = string(b)
	default:
		return fmt.Errorf("%w: sequence %s%s has no ID list", ErrIncomplete, parent, e.Name)
	}
	ids, err := parseIDList(list)
	if err != nil {
		return fmt.Errorf("sequence %s%s: %w", parent, e.Name, err)
	}
	if len(ids) != len(names) {
		return fmt.Errorf("sequence %s%s: %d IDs for %d frames", parent, e.Name, len(ids), len(names))
	}
	for i, n := range names {
		if err := CheckName(n); err != nil {
			return err
		}
		fe := &c4m.Entry{Name: n, C4ID: ids[i], Size: -1, Timestamp: c4m.NullTimestamp()}
		*out = append(*out, item{path: parent + n, entry: fe})
	}
	return nil
}

func parseIDList(s string) ([]c4.ID, error) {
	compact := strings.Join(strings.Fields(s), "")
	if len(compact) == 0 || len(compact)%90 != 0 {
		return nil, fmt.Errorf("ID list is not a sequence of 90-character C4 IDs")
	}
	ids := make([]c4.ID, 0, len(compact)/90)
	for i := 0; i < len(compact); i += 90 {
		id, err := c4.Parse(compact[i : i+90])
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}
