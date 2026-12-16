package view

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"
)

// A changeset is a c4m patch over a view: the parent view's ID on the first
// line, then the changed entries, exactly as the c4m library's EncodePatch
// writes it. Nothing follows the entries. A c4m file never ends with a bare
// C4 ID (it could not be the ID of the file that holds it), so the view a
// changeset produces is not written in it: whoever makes the changeset
// carries that view's ID beside it, and anyone can recompute it by applying
// the patch.
//
// A Chain is changesets one after another, which is c4m's append-only patch
// chain read from an external base. Every bare C4 ID line in it names the
// view before the section that follows: the base on the first line, and
// after that the view the sections so far produce. So appending a changeset
// to a chain is concatenation, each bare ID can be checked by applying the
// sections above it along changed paths, and the head, the view the last
// section produces, is recomputed, never read.
type Chain struct {
	// Base is the view the chain starts from (an external base on the
	// chain's first line).
	Base     c4.ID
	Sections []Section
	// Seal is set only for a chain written before 2026-11-09. Those ended
	// with the bare ID of the view they resolve to, which the format now
	// forbids. They are stored objects, named by ID in signed records, so
	// they are still read: Verify checks the line like any other bare ID,
	// and nothing here writes one.
	Seal c4.ID
}

// Section is one patch of a chain.
type Section struct {
	// Base is the bare C4 ID line before the section: the view it applies
	// to. The first section's is the chain's.
	Base  c4.ID
	Patch *c4m.Manifest
}

// EncodeChangeset writes patch as a changeset over parent.
func EncodeChangeset(parent c4.ID, patch *c4m.Manifest) ([]byte, error) {
	var buf bytes.Buffer
	if err := c4m.NewEncoder(&buf).EncodePatch(&c4m.PatchResult{Patch: patch, OldID: parent}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ReadChain decodes a changeset or a chain that starts from an external
// base: the form every changeset and every stream in this system has. The
// c4m library finds the sections.
func ReadChain(data []byte) (*Chain, error) {
	body, seal := splitSeal(data)
	sections, err := c4m.DecodePatchChain(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	ch := &Chain{Seal: seal}
	if len(sections) == 0 {
		// No entries at all: a chain with no sections is its base alone.
		line := strings.TrimSpace(string(body))
		if line == "" {
			return nil, errors.New("empty chain")
		}
		if ch.Base, err = c4.Parse(line); err != nil {
			return nil, errors.New("chain has no base: its first line must name a view")
		}
		return ch, nil
	}
	if sections[0].BaseID.IsNil() {
		return nil, errors.New("chain has no base: its first line must name a view")
	}
	ch.Base = sections[0].BaseID
	for _, s := range sections {
		m := &c4m.Manifest{Version: "1.0", Entries: s.Entries}
		m.SortEntries()
		ch.Sections = append(ch.Sections, Section{Base: s.BaseID, Patch: m})
	}
	return ch, nil
}

// Encode writes the chain as it is stored and served: its changesets one
// after another. A chain with no sections is its base's ID alone. A Seal is
// never written, so reading a chain in the old form and encoding it gives
// the same chain in the form the format allows.
func (ch *Chain) Encode() ([]byte, error) {
	if len(ch.Sections) == 0 {
		return []byte(ch.Base.String() + "\n"), nil
	}
	var out bytes.Buffer
	for i, sec := range ch.Sections {
		base := sec.Base
		if i == 0 {
			base = ch.Base // one fact, read from one place, as Verify does
		}
		cs, err := EncodeChangeset(base, sec.Patch)
		if err != nil {
			return nil, err
		}
		out.Write(cs)
	}
	return out.Bytes(), nil
}

// Verify applies each section to the view before it, along changed paths
// only, and returns the view after each section, in order. Every bare ID in
// the chain is checked against them: a section's Base must be the view the
// sections before it produce, and so must the Seal of a chain that has one.
// The last view is the chain's head. Nothing in the chain names it, so a
// reader that was told the head compares the two. On an error, the views
// returned are the ones the chain's own bare IDs confirmed.
func (ch *Chain) Verify(ctx context.Context, src RecordSource) ([]c4.ID, error) {
	if len(ch.Sections) == 0 && !ch.Seal.IsNil() && ch.Seal != ch.Base {
		return nil, fmt.Errorf("the chain has no sections and ends with %s, which is not its base %s", ch.Seal, ch.Base)
	}
	cur := ch.Base
	var out []c4.ID
	for i, sec := range ch.Sections {
		res, err := ApplyPatch(ctx, cur, sec.Patch, src)
		if err != nil {
			return out, fmt.Errorf("section %d: %w", i+1, err)
		}
		// The bare ID after the section, when the chain has one: the next
		// section's base, or the seal of a chain in the old form.
		named := ch.Seal
		if i+1 < len(ch.Sections) {
			named = ch.Sections[i+1].Base
		}
		if err := checkpoint(i+1, res.ID, named); err != nil {
			return out, err
		}
		cur = res.ID
		out = append(out, cur)
	}
	return out, nil
}

// checkpoint compares a bare C4 ID a chain names after a section (the next
// section's base, or the seal of a chain in the old form) with made, the
// state the sections up to and including that one make. A nil ID names
// nothing and passes. It is the one test of a chain's own IDs: Verify and
// the resolver both call it, so a chain is intact in one sense wherever
// the operator reads it, and in the sense core's c4m reader checks from
// 1.0.28. The first section's base is not compared here: it was checked by
// being read by that ID.
func checkpoint(section int, made, named c4.ID) error {
	if named.IsNil() || named == made {
		return nil
	}
	return fmt.Errorf("section %d: the patch produces %s, the chain says %s", section, made, named)
}

// checkFolderLine compares a folder line a section adds or changes, with
// children under it, with what the folder holds once the section is
// applied: heldID is the C4 ID of its one-level listing, heldSize what its
// contents give (null when a child's size is null). A stated C4 ID is
// checked, never trusted and never filled in; a stated size is checked
// when it is not null. A line that states another folder is refused,
// naming the folder and both sets of values: kept, the description would
// claim a folder nobody described. It is the one test of a section's
// folder lines, as checkpoint is for its bare IDs, and core's c4m reader
// makes the same check from 1.0.28. The resolver makes it: that is the
// path a person's source takes. The view engine (ApplyPatch,
// ApplyPatchFrom) does not: it reads what the operator's own writers made,
// which restate the computed line, and older and damaged data the
// operator carries forward or mends, which is a separate decision. A line
// restated byte for byte, and a line with a null C4 ID, are not passed to
// it.
func checkFolderLine(path string, stated *c4m.Entry, heldSize int64, heldID c4.ID) error {
	if stated.C4ID == heldID && (stated.Size < 0 || stated.Size == heldSize) {
		return nil
	}
	return fmt.Errorf("the folder %s states size %s and C4 ID %s; what it holds after the section gives size %s and C4 ID %s: its line is not the folder it lists, so the section is refused",
		path, sizeText(stated.Size), stated.C4ID, sizeText(heldSize), heldID)
}

// sizeText writes a size as a c4m line does, "-" for null.
func sizeText(n int64) string {
	if n < 0 {
		return "-"
	}
	return fmt.Sprint(n)
}

// splitSeal separates a chain over an external base from the bare C4 ID
// that ended it when it was written before 2026-11-09 (the view it resolves
// to, appended by hand). It returns that chain without the line, and the ID.
// Anything else comes back unchanged with a nil ID: a chain in the current
// form, a base alone, and a description with no external base, whose
// trailing ID is the c4m library's to judge.
//
// The line is recognised without reading entries: it is the last line that
// is not blank, it is a C4 ID and nothing else, and the first such line of
// the data is one too. The c4m library reads everything that remains.
// It is taken off first because the library's chain reader
// (c4m.DecodePatchChain) discards a trailing bare C4 ID unchecked, and
// Verify checks this one.
func splitSeal(data []byte) ([]byte, c4.ID) {
	start, last := lastLine(data)
	seal, ok := bareID(last)
	if !ok {
		return data, c4.ID{}
	}
	first := firstLine(data[:start])
	if first == "" {
		return data, c4.ID{} // the only line: a base, not a seal
	}
	if _, ok := bareID(first); !ok {
		return data, c4.ID{} // no external base: not one of ours
	}
	return data[:start], seal
}

// firstLine returns the first line of data that is not blank, trimmed.
func firstLine(data []byte) string {
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte("\n"))
		if t := strings.TrimSpace(string(line)); t != "" {
			return t
		}
		data = rest
	}
	return ""
}

// lastLine returns the last line of data that is not blank, trimmed, and
// where it starts. The line is "" when every line is blank.
func lastLine(data []byte) (start int, line string) {
	end := len(data)
	for end > 0 {
		stop := end
		if data[stop-1] == '\n' {
			stop--
		}
		begin := bytes.LastIndexByte(data[:stop], '\n') + 1
		if t := strings.TrimSpace(string(data[begin:stop])); t != "" {
			return begin, t
		}
		end = begin
	}
	return 0, ""
}

// bareID reports whether a trimmed line is one the c4m library reads as a
// bare C4 ID: 90 characters starting "c4" that parse. It is the library's
// test, so a line taken off here is exactly a line the library would have
// read as a boundary, and is checked instead of dropped.
func bareID(line string) (c4.ID, bool) {
	if len(line) != 90 || !strings.HasPrefix(line, "c4") {
		return c4.ID{}, false
	}
	id, err := c4.Parse(line)
	if err != nil {
		return c4.ID{}, false
	}
	return id, true
}

// ApplyPatch applies a c4m patch to the view base, the view it was made
// over, with c4m's patch semantics, matched by path: an entry identical in
// every field, as written, to the base's entry as recorded, with no
// children under it, removes that path (entriesIdentical); any other entry
// replaces it, projected as every view's entry is; a new path is added; a
// directory entry followed by children merges them. It reads only the
// base's records along the patch's paths. base must be a view: a record
// it reads that holds anything a view does not (a date, a mode beyond the
// executable bit, a link's size or C4 ID) is refused with ErrNotAView, and
// a patch over a description with dates is read by the resolver
// (FromBytes, FromID), which holds it as recorded.
func ApplyPatch(ctx context.Context, base c4.ID, patch *c4m.Manifest, src RecordSource) (*Applied, error) {
	t := &atree{ctx: ctx, src: src, root: &anode{base: base}}
	if err := applyPatchFrom(t, t, patch, false); err != nil {
		return nil, err
	}
	res := &Applied{Parent: base}
	root := t.identify(t.root, "", &res.Records)
	res.ID = root.C4ID
	return res, nil
}

// ApplyPatchFrom applies to the view target a patch that was made over the
// view base. A patch entry says what it means only against its own base:
// identical to what the base holds, it removes the path; anything else, it
// is the entry now at that path. Applied to another view as it stands, a
// write of something that view already holds would read as a removal. So
// each entry is read against base, and what it means is done to target: a
// path the patch removes is removed from target, and an entry the patch
// writes is written to target, over whatever target holds there. There is
// no conflict rule in this; a caller that wants one compares the paths.
//
// A directory entry with children under it is context for them and writes
// nothing itself: a write below it makes the directory where the target has
// none, and a removal below it does not. A write takes the place of what
// the target holds at its path whatever its kind, so a file written where
// the target has a directory takes the directory and all under it, and the
// result's Dropped names what went that way.
//
// With target equal to base this is ApplyPatch, but for the one shape it
// refuses (below). It is idempotent: applied again to its own result it
// changes nothing. The result carries the
// changeset over target that describes it, empty when nothing changed, and
// that changeset is an ordinary one: a chain it is appended to verifies by
// ApplyPatch alone.
//
// The c4m library has the same operation, with the same name, on whole c4m
// files. This is the form for a view loaded from records along the changed
// paths, and it follows the library's rule that a name is one thing
// whatever its kind. Three questions about a patch carried to another view
// were decided on 2026-11-13 under the maintainer's standing instruction
// (c4 #89; reversible, and held for his confirmation), and this follows
// them: a removal leaves a thing of the other kind that has taken the path
// since; an empty directory written where the target holds a directory
// says only that the directory exists, and leaves it as it is (a unit that
// ran mkdir does not remove what another unit wrote there); and a
// directory written by its C4 ID alone where a different directory already
// is, in the patch's base or in the target, is refused. Capture never writes
// one.
func ApplyPatchFrom(ctx context.Context, target, base c4.ID, patch *c4m.Manifest, src RecordSource) (*Applied, error) {
	tt := &atree{ctx: ctx, src: src, root: &anode{base: target}}
	tb := tt
	if base != target {
		tb = &atree{ctx: ctx, src: src, root: &anode{base: base}}
	}
	if err := applyPatchFrom(tt, tb, patch, true); err != nil {
		return nil, err
	}
	res, err := tt.applied(target)
	if err != nil {
		return nil, err
	}
	res.Dropped = tt.dropped
	return res, nil
}

// applyPatchFrom walks a patch once. What each entry means is read from
// tb, the tree the patch was made over; the edit is made in tt. They are
// one tree when a patch is applied to its own base, and tb is never edited
// otherwise. carried says the patch is being taken to a view by
// ApplyPatchFrom, which refuses the one shape whose meaning there is not
// ruled; ApplyPatch reads that shape as it always has.
func applyPatchFrom(tt, tb *atree, patch *c4m.Manifest, carried bool) error {
	same := tt == tb
	var stack []string
	// A write of one kind where the patch's own base holds the other kind
	// of the same name, keyed by the old entry's path: refused once the
	// patch is applied unless a line of it restates that entry to remove
	// it (a directory replaced by a file is written as the file first,
	// then the directory restated). removed holds those restatements.
	over := map[string]string{}
	removed := map[string]bool{}
	entries := patch.Entries
	for i, e := range entries {
		if e.Depth > len(stack) {
			return fmt.Errorf("malformed patch: %q at depth %d has no parent", e.Name, e.Depth)
		}
		stack = stack[:e.Depth]
		if err := CheckName(e.Name); err != nil {
			return err
		}
		if e.IsSequence {
			// A view holds no sequence (its records refuse one), so a range
			// is not taken for a file named like it.
			return fmt.Errorf("%s%s is a sequence: a view holds files, so its members must be listed", strings.Join(stack, ""), e.Name)
		}
		dirs := splitDir(strings.Join(stack, ""))
		pe := Project(e)
		name := pe.Name
		hasChildren := i+1 < len(entries) && entries[i+1].Depth > e.Depth

		// What the patch's own base holds at this path decides what the
		// entry means, whatever an earlier entry of this patch has done
		// since: a directory replaced by a file is written as the file,
		// then the directory restated (files sort first), and by then the
		// file's entry has taken the directory out. Applied in place, the
		// directories on the way are made, as a write below them needs.
		from, err := tb.walkTo(dirs, same)
		if err != nil {
			return err
		}
		var existing, recorded *c4m.Entry
		had := false
		if from != nil {
			existing, had = from.orig[name]
			recorded = from.stored[name]
		}
		if recorded == nil {
			recorded = existing
		}
		path := strings.Join(stack, "")
		// Identical to the base's entry as its record holds it (the spec's
		// "as recorded"), not as projected: a patch made over a record
		// written before a projection change restates the entry as written.
		if had && !hasChildren && entriesIdentical(recorded, e) {
			// An exact restatement: the patch removes the path. In another
			// tree there may be nothing there to remove.
			removed[path+name] = true
			to := from
			if !same {
				if to, err = tt.walkTo(dirs, false); err != nil {
					return err
				}
			}
			if to != nil {
				delete(to.files, name)
				if to.dirs[name] != nil {
					delete(to.dirs, name)
					tt.dropped = append(tt.dropped, path+name)
				}
			}
			if pe.IsDir() {
				stack = append(stack, name)
			}
			continue
		}
		if !same && pe.IsDir() && hasChildren {
			// A directory restated for what follows under it: the patch
			// changes those paths, not the directory. A write under it
			// makes it where the target has none; a removal under it must
			// not, or a directory the target no longer has would come back
			// empty.
			stack = append(stack, name)
			continue
		}
		to := from
		if !same {
			if to, err = tt.walkTo(dirs, true); err != nil {
				return err
			}
		}
		if !pe.IsDir() {
			if from != nil && from.orig[name+"/"] != nil {
				over[path+name+"/"] = path + name
			}
			// What the target holds of the other kind is replaced, as it
			// always has been: a carried patch's fold depends on it. Over
			// the patch's own base the check above decides.
			if to.dirs[name+"/"] != nil {
				delete(to.dirs, name+"/")
				tt.dropped = append(tt.dropped, path+name+"/")
			}
			pe.Depth = 0
			to.files[name] = pe
			continue
		}
		// A directory written by its C4 ID alone where a different directory
		// already is, in the patch's own base or in the target: refused (c4
		// #89's second rule), since replacing takes what another unit wrote
		// and leaving drops what this one wrote, either silently. Capture never writes such an
		// entry (a changed directory is followed by its changes). Carried
		// to a view it is refused, whatever the view holds, so one patch
		// has one answer.
		byID := !hasChildren && !pe.C4ID.IsNil() && pe.C4ID != emptyID
		if carried && byID && had && existing.IsDir() {
			return byIDOverDirectory(path + name)
		}
		if f := strings.TrimSuffix(name, "/"); from != nil && from.orig[f] != nil {
			over[path+f] = path + name
		}
		if f := strings.TrimSuffix(name, "/"); to.files[f] != nil {
			delete(to.files, f)
			tt.dropped = append(tt.dropped, path+f)
		}
		child, ok := to.dirs[name]
		switch {
		case !ok && !hasChildren && !pe.C4ID.IsNil():
			// A new directory by ID alone: its record says what it holds.
			to.dirs[name] = &anode{name: name, base: pe.C4ID, entry: pe}
		case !ok:
			// A new directory with its children following, or one that
			// names no contents at all, which is taken as empty. It is
			// dirty from the start, so it is identified from what it holds
			// even when no entry follows under it.
			to.dirs[name] = &anode{name: name, loaded: true, dirty: true, files: map[string]*c4m.Entry{}, dirs: map[string]*anode{}}
		case hasChildren, pe.C4ID.IsNil(), pe.C4ID == emptyID, pe.C4ID == child.base && !child.dirty:
			// The directory is there. Its children follow, or the entry
			// brings nothing the directory lacks: a directory made empty
			// beside one that others have filled (two units both running
			// mkdir -p) leaves what the others wrote.
		case !carried && pe.C4ID == child.base:
			// Restated by its own C4 ID while this patch changes what is
			// under it: the directory is left to what the patch writes.
		default:
			// Restated by a different C4 ID alone, by the plain rule too:
			// whether that replaces the directory or only its line is not
			// settled (c4m SPECIFICATION.md, "Patch Entry Semantics", says
			// the entry replaces "the original" and not which), and the
			// resolver refuses it alike (resolve.go), so a chain never
			// verifies to one view and mounts as another.
			return byIDOverDirectory(path + name)
		}
		stack = append(stack, name)
	}
	// One kind written over the other in the patch's own base, the old
	// entry left in place: by the specification's name matching x and x/
	// are two entries, so the result would hold both. The operator's own
	// changesets restate the old entry, which removes it.
	olds := make([]string, 0, len(over))
	for old := range over {
		olds = append(olds, old)
	}
	sort.Strings(olds)
	for _, old := range olds {
		if !removed[old] {
			return fileAndDirectory(over[old])
		}
	}
	return nil
}

// byIDOverDirectory is the refusal, by both readers alike, of a directory
// restated by a different C4 ID alone with no children listed.
func byIDOverDirectory(path string) error {
	return fmt.Errorf("%s is written by its C4 ID alone where a different directory already is: whether that replaces the directory or only its line is not settled, so the patch is refused; list the children that change, or give the directory a new name", path)
}

// fileAndDirectory is the refusal, by both readers alike, of a result that
// would hold a file and a directory of one name.
func fileAndDirectory(path string) error {
	n := strings.TrimSuffix(path, "/")
	return fmt.Errorf("%s and %s/ would both be in the result: a patch replaces a file with a directory, or a directory with a file, only by restating the old one exactly to remove it; restate it, or give the new one a new name", n, n)
}

// ExportChain writes a chain with its base listing in full instead of an
// external base reference, so tools that read only the chain text (the c4
// CLI's log) see every version as a whole tree. The base's ID follows the
// listing as the boundary before the first section; a chain with no
// sections is the listing alone.
func ExportChain(ctx context.Context, chain []byte, src RecordSource) ([]byte, error) {
	ch, err := ReadChain(chain)
	if err != nil {
		return nil, err
	}
	base, err := Load(ctx, ch.Base, src, 16)
	if err != nil {
		return nil, err
	}
	listing, err := base.Marshal()
	if err != nil {
		return nil, err
	}
	if len(ch.Sections) == 0 {
		return listing, nil
	}
	sections, err := ch.Encode()
	if err != nil {
		return nil, err
	}
	return append(listing, sections...), nil
}
