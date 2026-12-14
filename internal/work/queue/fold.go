package queue

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"

	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/storeurl"
	c4view "github.com/Avalanche-io/c4-operator/internal/view"
	"github.com/Avalanche-io/c4-operator/internal/work/class"
)

// StoreFunc opens a project's store.
type StoreFunc func(ctx context.Context, project string) (*storeurl.Sharded, error)

// output is a job's output: one view, built by folding each unit's
// captured changeset into it as the unit finishes, and the chain of those
// folds. Each fold is written into the chain as a changeset over the output
// before it, so every bare ID in the chain is an intermediate output that
// can be verified and mounted (DESIGN.md sections 2.5 and 10.5). The output
// after the last fold is view, kept beside the chain: a c4m file never ends
// with a bare C4 ID.
type output struct {
	view c4.ID
	// id is the stored chain's head: the newest block, one fold's patch
	// whose first line names the block before (chainBlock), or every
	// chainRestEvery blocks the view before it, whose listing is stored, so
	// a reader resolves at most that many blocks. Before any fold it is the
	// job's input view itself. blocks counts the blocks since the last that
	// rests on a view. Until 2026-11-12 the chain was the whole text of the
	// folds so far, stored again on every fold: quadratic.
	id     c4.ID
	blocks int
	// input is the job's input view, the base of its first fold: a refold
	// of nothing starts from it. Kept in the index (Index.Input).
	input c4.ID
	// base is the stored chain's first line as load read it: the input of a
	// job whose chain is from before blocks and whose index has no input.
	loadedBase c4.ID
	// cut lists, in order, every head a rest cut off from the head (a block,
	// or a chain from before blocks): with the head they are the whole
	// history, which the job record names (historyBytes). spine is cut as
	// stored, an ID list; the index names it.
	cut    []c4.ID
	spine  c4.ID
	folded map[int]int // unit -> folds of it (a resumed unit folds each yield)
	// paths written by earlier folds, for conflict reports. In memory
	// only: after a restart conflicts are found among new folds only.
	writer    map[string]int
	conflicts []string
	// effects holds, for each path a fold changed, the unit that changed
	// it and what it left there. cleared holds each folder a fold removed
	// or replaced whole. A later fold of a parallel unit is checked
	// against both (conflictOf). They are rebuilt from the fold log when
	// the output is loaded (replayEffects), so a restart forgets nothing.
	effects map[string]effect
	cleared map[string]effect
	// under indexes effects by folder: for each folder, the units that
	// wrote under it and the first path each wrote, so a fold clearing a
	// folder finds a parallel unit's write there without scanning every
	// effect.
	under map[string]map[int]string
	// parallel reports whether two units are parallel, meaning neither
	// must succeed before the other; nil means every two units are.
	parallel func(a, b int) bool
	// replay marks folds being applied again, as by a refold: each was
	// taken once already, so a conflict among them is reported, not
	// refused.
	replay bool
	// refused are the folds refused for a conflict, kept in the index so
	// the refused unit's work stays reachable. newRefused counts those not
	// yet in a stored segment.
	refused    []Refusal
	newRefused int
	count      int
	// records maps each file the job wrote to the task record of the unit
	// that wrote it; index is its stored form.
	records map[string]string
	units   map[int]string // unit -> its latest task record
	index   c4.ID
	dirty   bool
	// What changed since index was stored, for the next segment: records
	// and units set, folds appended (the last newFolds), and whether an
	// earlier fold was changed in place (rewrite: the next is a checkpoint).
	// segs counts the segments since the last checkpoint.
	newRecords map[string]string
	newUnits   map[int]string
	newFolds   int
	rewrite    bool
	segs       int
	// folds is every fold in order, kept in the index, so the output can
	// be rebuilt without some units' changesets (refoldOutput).
	folds []Fold
	// fresh are the paths folded this tick, for the questions about them
	// (escalate.go).
	fresh []freshPath
}

// Fold is one fold of a job's output: the unit, its changeset and its task
// record, and the run that produced them.
type Fold struct {
	Unit      int    `json:"unit"`
	Changeset string `json:"changeset"`
	Record    string `json:"record,omitempty"`
	// Run names the run of the unit: its pod's UID. A run in the log is
	// never folded again. Empty for a reused computation, which has no run
	// of its own and is folded as its unit is marked succeeded: its record
	// is the earlier run's, and that run is not this fold's.
	Run string `json:"run,omitempty"`
	// BeforeRuns marks a fold read from an index written before folds
	// named their runs, whose task record is not there to say which pod
	// it was of (the node had no signer, or the record cannot be read).
	// Nothing says whether a finished pod of that unit with that changeset
	// is this fold's run or a later one, so such a pod is folded, and
	// reported, once (fold).
	BeforeRuns bool `json:"beforeRuns,omitempty"`
	// Effects is what the fold left in the output: for each file path, the
	// entry it wrote or that it removed it, and each folder it removed or
	// replaced whole (ending in "/"). A restart reads them back to know
	// what each unit wrote (replayEffects), so it costs what the job
	// changed. Always written, empty when the fold changed nothing; nil in
	// a fold from before 2026-12-14, which recorded none.
	Effects map[string]string `json:"effects"`
}

func newOutput() *output {
	return &output{folded: map[int]int{}, writer: map[string]int{}, records: map[string]string{}, units: map[int]string{},
		effects: map[string]effect{}, cleared: map[string]effect{}, under: map[string]map[int]string{}}
}

// indexVersion is the version of an index whose folds name their runs.
const indexVersion = 2

// Index is a job's provenance index as stored: one object, or (since
// 2026-11-12) a segment that names the one before it (Prev) and holds only
// what changed since: the records and units set, the folds appended, and
// the output after them. A segment with no Prev is the whole index, a
// checkpoint, written every indexCheckpointEvery segments and whenever an
// earlier fold changes. ReadIndex folds a head's segments into one Index.
// Before, every change stored the whole index again, so a job folded n
// times stored n indexes of up to n folds each: quadratic.
type Index struct {
	// Version is indexVersion, or absent in an index written before folds
	// named their runs (loadIndex gives those their runs).
	Version int               `json:"version,omitempty"`
	Job     string            `json:"job"`
	Output  string            `json:"output"`
	Input   string            `json:"input,omitempty"`  // the job's input view, the first fold's base
	Spine   string            `json:"spine,omitempty"`  // the heads the chain's rests cut off, an ID list
	Blocks  int               `json:"blocks,omitempty"` // the blocks since the head's last rest on a view
	Prev    string            `json:"prev,omitempty"`   // the segment before; empty in a whole index
	Records map[string]string `json:"records"`          // path -> task record ID
	Units   map[int]string    `json:"units"`            // unit -> its latest task record ID
	Folds   []Fold            `json:"folds,omitempty"`
	// Refused are the folds refused because their writes did not commute
	// with a parallel unit's (since 2026-12-14). A manager from before
	// reads past them, as the old rule would have taken them.
	Refused []Refusal `json:"refused,omitempty"`
}

// Refusal is a fold refused for a conflict: the refused unit's changeset
// and task record, which stay in the store, the run, and why.
type Refusal struct {
	Unit      int    `json:"unit"`
	Changeset string `json:"changeset"`
	Record    string `json:"record,omitempty"`
	Run       string `json:"run,omitempty"`
	Why       string `json:"why"`
}

// segment is how a segment is stored: its folds under appended, and folds
// a string, so that a manager from before segments, which reads folds as
// a list, fails on a segment (its fold waits, the HUD answers an error)
// instead of taking it for the whole index, folding again what it has
// already folded and writing over the history with what it read.
type segment struct {
	Version  int               `json:"version,omitempty"`
	Job      string            `json:"job"`
	Output   string            `json:"output"`
	Input    string            `json:"input,omitempty"`
	Spine    string            `json:"spine,omitempty"`
	Blocks   int               `json:"blocks,omitempty"`
	Prev     string            `json:"prev"`
	Records  map[string]string `json:"records"`
	Units    map[int]string    `json:"units"`
	Appended []Fold            `json:"appended,omitempty"`
	Folds    string            `json:"folds"`
	Refused  []Refusal         `json:"refused,omitempty"` // refused since Prev
}

const segmentMark = "a segment of a provenance index: read it from its head"

// stored is how readIndex reads either form: a whole index's folds are a
// list, a segment's are under appended.
type stored struct {
	Index
	Folds    json.RawMessage `json:"folds,omitempty"`
	Appended []Fold          `json:"appended,omitempty"`
}

// indexCheckpointEvery is how many segments follow a whole index before
// the next: a reader reads at most this many and one more, and a job
// folded n times stores n/64 whole indexes, not n.
const indexCheckpointEvery = 64

// maxIndexSegments bounds how many segments ReadIndex follows.
const maxIndexSegments = 4 * indexCheckpointEvery

// ReadIndex reads the provenance index whose head is id: a whole index,
// or a segment, folded with the ones it names back to a whole index.
func ReadIndex(st c4view.Store, id c4.ID) (*Index, error) {
	ix, _, err := readIndex(st, id)
	return ix, err
}

// readIndex is ReadIndex, saying also how many segments came after the
// whole index.
func readIndex(st c4view.Store, id c4.ID) (*Index, int, error) {
	var segs []Index
	for cur := id; ; {
		if len(segs) >= maxIndexSegments {
			return nil, 0, fmt.Errorf("provenance index %s: more than %d segments", id, maxIndexSegments)
		}
		data, err := c4view.ReadObject(st, cur)
		if err != nil {
			return nil, 0, err
		}
		var raw stored
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, 0, fmt.Errorf("provenance index segment %s: %w", cur, err)
		}
		ix := raw.Index
		if ix.Prev != "" {
			ix.Folds = raw.Appended
		} else if len(raw.Folds) > 0 {
			if err := json.Unmarshal(raw.Folds, &ix.Folds); err != nil {
				return nil, 0, fmt.Errorf("provenance index %s: folds: %w", cur, err)
			}
		}
		segs = append(segs, ix)
		if ix.Prev == "" {
			break
		}
		next, err := c4.Parse(ix.Prev)
		if err != nil {
			return nil, 0, fmt.Errorf("provenance index segment %s: prev: %w", cur, err)
		}
		cur = next
	}
	out := segs[len(segs)-1]
	if out.Records == nil {
		out.Records = map[string]string{}
	}
	if out.Units == nil {
		out.Units = map[int]string{}
	}
	for i := len(segs) - 2; i >= 0; i-- {
		d := segs[i]
		for k, v := range d.Records {
			out.Records[k] = v
		}
		for k, v := range d.Units {
			out.Units[k] = v
		}
		out.Folds = append(out.Folds, d.Folds...)
		out.Refused = append(out.Refused, d.Refused...)
		out.Output, out.Version = d.Output, d.Version
		if d.Input != "" {
			out.Input = d.Input
		}
		if d.Spine != "" {
			out.Spine = d.Spine
		}
		out.Blocks = d.Blocks
	}
	out.Prev = ""
	return &out, len(segs) - 1, nil
}

// saveIndex stores the provenance index when it changed.
func (o *output) saveIndex(ctx context.Context, st *storeurl.Sharded, job string) error {
	if !o.dirty {
		return nil
	}
	full := o.index.IsNil() || o.rewrite || o.segs >= indexCheckpointEvery || o.newFolds > len(o.folds)
	var b []byte
	var err error
	if full {
		b, err = json.Marshal(Index{Version: indexVersion, Job: job, Output: o.view.String(), Input: idString(o.input), Spine: idString(o.spine), Blocks: o.blocks, Records: o.records, Units: o.units, Folds: o.folds, Refused: o.refused})
	} else {
		b, err = json.Marshal(segment{Version: indexVersion, Job: job, Output: o.view.String(), Input: idString(o.input), Spine: idString(o.spine), Blocks: o.blocks, Prev: o.index.String(),
			Records: o.newRecords, Units: o.newUnits, Appended: o.folds[len(o.folds)-o.newFolds:], Folds: segmentMark,
			Refused: o.refused[len(o.refused)-o.newRefused:]})
	}
	if err != nil {
		return err
	}
	id, err := st.PutBytes(ctx, b)
	if err != nil {
		return err
	}
	o.index, o.dirty = id, false
	o.newRecords, o.newUnits, o.newFolds, o.newRefused, o.rewrite = nil, nil, 0, 0, false
	if full {
		o.segs = 0
	} else {
		o.segs++
	}
	return nil
}

// errIndexNotConverted marks an index from before folds named their runs
// that could not be given them this tick, because the store could not be
// asked for a fold's task record. Nothing is known about that fold until it
// can, so nothing of the job is folded meanwhile.
var errIndexNotConverted = errors.New("the index from before the upgrade is not converted yet")

// loadIndex restores the provenance index after a restart.
//
// An index written before folds named their runs is given them here, from
// its own entries: each carries the fold's task record, and the record
// names the pod it was signed for. So after an upgrade a finished pod that
// is still listed is known as folded, and is not folded again over what
// other units have written since. That holds for a unit that succeeded and
// for one that yielded alike, where the job's status could speak only for
// the first, and wrongly when a rework had begun and the status had not
// been written.
//
// It is done whole or not at all, and can be done again. Every entry is
// settled first: it gets its run, or it is marked as having none
// (Fold.BeforeRuns) because the record is not in the store, is not the
// object its ID names, does not verify, or is not this fold's. Then the
// index is saved with its version, and only then does loadIndex return, so
// no fold of the job is made before that. A store that cannot be asked
// settles nothing: the error is errIndexNotConverted, the index stays as
// it was, and the next tick starts over, as a manager that stopped part
// way does.
//
// What was found wrong with a record is returned in says, for the job's
// conflicts; a record that is simply not there says nothing.
func (o *output) loadIndex(ctx context.Context, st *storeurl.Sharded, id, job string, roots *x509.CertPool, read map[string]recordRun, asked *int) (says []string, err error) {
	pid, err := c4.Parse(id)
	if err != nil {
		return nil, err
	}
	head, segs, err := readIndex(st, pid)
	if err != nil {
		return nil, err
	}
	ix := *head
	// Every fold with no run is settled, whatever the others have: an old
	// index a run-naming manager later added to has both kinds.
	if ix.Version < indexVersion {
		for i := range ix.Folds {
			f := &ix.Folds[i]
			if f.Run != "" {
				continue
			}
			// Kept by the fold, not by the record alone: two folds can
			// name one record (a unit's run, and a reuse of it), and what
			// the record says differs for each.
			key := fmt.Sprintf("%d %s %s", f.Unit, f.Changeset, f.Record)
			r, ok := read[key]
			if !ok {
				if asked != nil && *asked >= maxRecordReadsPerTick {
					return nil, fmt.Errorf("%w: %d of its %d folds settled so far", errIndexNotConverted, i, len(ix.Folds))
				}
				if asked != nil {
					*asked++
				}
				if r, err = runOfRecord(st, roots, job, f); err != nil {
					return nil, fmt.Errorf("%w: the task record of unit %d's fold: %v", errIndexNotConverted, f.Unit, err)
				}
				if read != nil {
					read[key] = r
				}
			}
			if r.why != "" {
				says = append(says, fmt.Sprintf("unit %d's fold from before the upgrade: %s; which run it was of is not known", f.Unit, r.why))
			}
			f.Run, f.BeforeRuns = r.run, r.run == "" && !r.reused
		}
	}
	was := *o
	if ix.Records != nil {
		o.records = ix.Records
	}
	if ix.Units != nil {
		o.units = ix.Units
	}
	o.folds = ix.Folds
	o.refused = ix.Refused
	for _, r := range ix.Refused {
		says = append(says, r.Why)
	}
	o.index, o.segs = pid, segs
	if in, err := c4.Parse(ix.Input); err == nil && ix.Input != "" {
		o.input = in
	} else if o.input.IsNil() {
		o.input = o.loadedBase // an index from before it kept the input
	}
	if ix.Spine != "" {
		sp, err := c4.Parse(ix.Spine)
		if err != nil {
			return nil, fmt.Errorf("provenance index: spine: %w", err)
		}
		cut, err := readIDList(st, sp)
		if err != nil {
			return nil, fmt.Errorf("provenance index: spine %s: %w", sp, err)
		}
		o.spine, o.cut = sp, cut
	}
	if ix.Spine != "" || ix.Input != "" {
		// An index that kept them knows how many blocks follow the head's
		// last rest, so a restart does not rest the chain (which would cut
		// a head into the spine per restart).
		o.blocks = ix.Blocks
	}
	if ix.Version < indexVersion && len(ix.Folds) > 0 {
		o.dirty, o.rewrite = true, true // its folds were given their runs: stored whole
		if err := o.saveIndex(ctx, st, job); err != nil {
			*o = was
			return nil, fmt.Errorf("%w: saving it: %v", errIndexNotConverted, err)
		}
	}
	return says, nil
}

// maxRecordReadsPerTick bounds the store reads one tick spends converting
// old indexes, over all its jobs and however many folds ask (the count is
// the queue's, reset each tick). What was read is kept (loadOutput), so a
// long log is converted over several ticks, and still saved only when
// every fold is settled.
const maxRecordReadsPerTick = 64

// recordRun is what a fold's task record says of its run.
type recordRun struct {
	run string // the pod's UID, when the record can be believed
	why string // what is wrong with the record, when something is
	// reused: the record is a good one of another unit or job, so the fold
	// is a reused computation and has no run of its own.
	reused bool
}

// runOfRecord reads what the fold f's task record says of its run. An
// error is the store failing to answer, which says nothing about the
// record. A record the store simply does not hold says nothing either,
// and leaves the fold with no run.
//
// The record is checked as far as that costs nothing: its bytes must hash
// to the ID the index names, it must be a task record of this fold's
// changeset, and where the queue has the farm's roots its signature and
// signer are verified. Without roots it is believed as far as the index
// that names it, which is not signed either. A good record of another
// unit, or of another job, is a reused computation's: the fold was made
// from that earlier run's record and has no run of its own. A record that
// names no job or unit (the node could no longer see the pod when it
// signed) is taken as the fold's own: the other reading would fold every
// such pod again.
func runOfRecord(st *storeurl.Sharded, roots *x509.CertPool, job string, f *Fold) (recordRun, error) {
	wrong := func(format string, args ...any) (recordRun, error) {
		return recordRun{why: fmt.Sprintf(format, args...)}, nil
	}
	if f.Record == "" {
		return recordRun{}, nil
	}
	id, err := c4.Parse(f.Record)
	if err != nil {
		return wrong("its task record ID %q is not a C4 ID", f.Record)
	}
	data, err := c4view.ReadObject(st, id)
	if errors.Is(err, storeurl.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return recordRun{}, nil
	}
	if err != nil {
		return recordRun{}, err
	}
	short := shortRecord(f.Record)
	var pred json.RawMessage
	if roots != nil {
		vr, err := provenance.VerifyBundle(data, roots)
		if err != nil {
			return wrong("its task record %s does not verify (%v)", short, err)
		}
		if vr.PredicateType != provenance.PredicateTask {
			return wrong("record %s is a %s record, not a task record", short, vr.PredicateType)
		}
		if err := provenance.CheckSigner(vr); err != nil {
			return wrong("its task record %s: %v", short, err)
		}
		pred = vr.Predicate
	} else {
		var b provenance.Bundle
		var stmt provenance.AnyStatement
		if json.Unmarshal(data, &b) != nil {
			return wrong("record %s is not a task record", short)
		}
		payload, err := base64.StdEncoding.DecodeString(b.DSSEEnvelope.Payload)
		if err != nil || json.Unmarshal(payload, &stmt) != nil || stmt.PredicateType != provenance.PredicateTask {
			return wrong("record %s is not a task record", short)
		}
		pred = stmt.Predicate
	}
	var task provenance.TaskPredicate
	if err := json.Unmarshal(pred, &task); err != nil {
		return wrong("its task record %s does not read (%v)", short, err)
	}
	if task.Output.Changeset != f.Changeset {
		return wrong("its task record %s is of another changeset", short)
	}
	inv := task.Invocation
	if inv.Unit != "" && inv.Unit != strconv.Itoa(f.Unit) || inv.Job != "" && inv.Namespace+"/"+inv.Job != job {
		return recordRun{reused: true}, nil
	}
	if inv.PodUID == "" {
		return wrong("its task record %s names no pod", short)
	}
	return recordRun{run: inv.PodUID}, nil
}

// load restores an output after a restart: the head of its stored chain
// (status.output.chain, `blocks:` marked, or an unmarked chain from before
// blocks), and the view the job's status keeps beside it. An old chain that
// ends with that view's ID has the line checked.
func (o *output) load(st *storeurl.Sharded, chainID, viewID string) error {
	id, err := c4.Parse(strings.TrimPrefix(chainID, chainField))
	if err != nil {
		return err
	}
	view, err := c4.Parse(viewID)
	if err != nil {
		return fmt.Errorf("output view %q: %w", viewID, err)
	}
	// Until the index says how many blocks follow the head's last rest
	// (loadIndex), the next block rests on the view: the chain is a block,
	// a whole chain from before blocks (still read as it was, and cut into
	// the spine by that rest), or the view.
	o.id, o.view, o.blocks = id, view, chainRestEvery
	if id == view {
		return nil
	}
	data, err := c4view.ReadObject(st, id)
	if err != nil {
		return err
	}
	ch, err := c4view.ReadChain(data)
	if err != nil {
		return fmt.Errorf("chain %s: %w", chainID, err)
	}
	if !ch.Seal.IsNil() && ch.Seal != view {
		return fmt.Errorf("chain %s ends with %s, and the job's output is %s", chainID, ch.Seal, view)
	}
	o.loadedBase = ch.Base
	return nil
}

// chainRestEvery is how many blocks follow one that rests on a view
// before the next does: resolving a chain's head reads at most this many.
const chainRestEvery = 64

// chainBlock is one fold's section as a block of the chain: the
// changeset's patch, decoded and encoded again by the c4m library with
// on's ID as its first line (a block before, or a view whose listing is
// stored: the spec's external base reference). A block holds one section,
// never more.
func chainBlock(changeset []byte, on c4.ID) ([]byte, error) {
	m, err := c4m.NewDecoder(bytes.NewReader(changeset)).Decode()
	if err != nil {
		return nil, err
	}
	m.Base = c4.ID{}
	var buf bytes.Buffer
	if err := c4m.NewEncoder(&buf).EncodePatch(&c4m.PatchResult{OldID: on, Patch: m}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// chainField marks the chain in a job's status as a head of blocks, so that
// a manager from before blocks, which parses the field as a C4 ID, fails on
// it (its fold waits) rather than taking a block for a whole chain and
// appending to it, which resolves wrong.
const chainField = "blocks:"

// idList is ids as an ID list, one per line, in order, as readIDList
// reads it back. It is the job's own record, read only here; a range's
// frame list in a c4m is a different object, its IDs concatenated.
func idList(ids []c4.ID) []byte {
	var b bytes.Buffer
	for _, id := range ids {
		b.WriteString(id.String())
		b.WriteByte('\n')
	}
	return b.Bytes()
}

func readIDList(st c4view.Store, id c4.ID) ([]c4.ID, error) {
	data, err := c4view.ReadObject(st, id)
	if err != nil {
		return nil, err
	}
	var out []c4.ID
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		x, err := c4.Parse(line)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

// historyBytes is the job's whole chain history as an ID list: every head
// a rest cut off, then the head. The job record names it (chain).
func (o *output) historyBytes() []byte {
	ids := o.cut[:len(o.cut):len(o.cut)]
	if !o.id.IsNil() {
		ids = append(ids, o.id)
	}
	return idList(ids)
}

func idString(id c4.ID) string {
	if id.IsNil() {
		return ""
	}
	return id.String()
}

// fold brings one run of a unit, the changeset its capture produced, into
// the job's output.
//
// The changeset is a patch over the unit's own input, and the output is
// another view: other units have been folded into it, and so may this one
// have been. A patch entry means a write or a removal by what its own base
// holds, so each section is read against the view it was made over and what
// it means is done to the output (view.ApplyPatchFrom). Applied to the
// output as it stands, a file two units wrote alike, or one unit wrote
// twice, would be removed.
//
// Parallel units' writes must commute: applied in either order, they give
// one output. Where they don't, it is a race, and "a race is an
// incorrectly defined job" (the maintainer, 2026-11-24). So a fold whose
// effect on the output meets a parallel unit's is refused (conflictOf):
// the output stays as it was, the unit is failed and not retried, and the
// job fails. What the refused unit made is not thrown away: its changeset
// stays in the store, and the refusal and the index name it (Refusal).
// "Doesn't commute" is what core's three-way merge reports as a conflict
// (c4m.Merge), plus two cases the merge does not report, each named where
// it is found: a difference in the executable bit, and a folder removed
// against a write under it. Units ordered by the unit graph (After) are
// not parallel: a later one's write is the next state.
//
// One thing is refused: a changeset that writes a directory by its C4 ID
// alone where a different directory already is (view.ApplyPatchFrom; c4
// #89's second rule, decided under the maintainer's standing instruction). Capture never writes one. Such a fold fails every
// tick and leaves the unit finishing, and the job's status says why
// (foldChangeset).
//
// A run is folded once. Its pod can be seen again (after a restart the
// queue has no memory, and a finished pod may still be there), and folding
// it a second time would not always be nothing: if another unit wrote the
// same path in between, the second fold would put this unit's write back
// over it. So the fold log carries the run, and a run in the log is not
// folded again. A unit that runs again is another run, and is folded: its
// write is the later one.
//
// Nothing of the output changes unless the whole fold is stored: not the
// chain, and not the writers, records or conflicts kept beside it.
func (q *Queue) fold(ctx context.Context, st *storeurl.Sharded, o *output, f Fold) error {
	idx := f.Unit
	if f.Run != "" {
		for _, done := range o.folds {
			if done.Run == f.Run {
				return nil
			}
		}
		// A run refused once stays refused: it is in the index as such.
		for _, r := range o.refused {
			if r.Run == f.Run {
				return nil
			}
		}
	}
	id, err := c4.Parse(f.Changeset)
	if err != nil {
		return err
	}
	data, err := c4view.ReadObject(st, id)
	if err != nil {
		return err
	}
	cs, err := c4view.ReadChain(data)
	if err != nil {
		return fmt.Errorf("changeset %s: %w", f.Changeset, err)
	}
	if len(cs.Sections) == 0 {
		return nil
	}
	cur := o.view
	if cur.IsNil() {
		cur = cs.Base
	}
	input := o.input
	if input.IsNil() {
		input = o.loadedBase // a chain from before blocks, with no index to keep it
	}
	if input.IsNil() {
		input = cur
	}
	ap, err := applyFold(ctx, st, cur, cs)
	if err != nil {
		return fmt.Errorf("fold unit %d: %w", idx, err)
	}
	writes, cleared := effectsOf(ap.changes)
	var conflicts []string
	if c := o.conflictOf(idx, writes, cleared); c != nil {
		c.Changeset, c.Record = f.Changeset, f.Record
		if !o.replay {
			return c
		}
		// Taken once already, before this rule or before the restart:
		// it cannot be taken back, so it is reported.
		conflicts = append(conflicts, "found among folds already taken: "+c.Error())
	}
	// The head moves only when the whole fold is stored, so a fold that
	// fails and is tried again never stores a section twice in the chain.
	head, blocks, cut, spine := o.id, o.blocks, o.cut, o.spine
	for i, res := range ap.results {
		for _, r := range res.Records {
			if _, err := st.PutBytes(ctx, r.Data); err != nil {
				return err
			}
		}
		on := ap.bases[i]
		// What the section did to the output, as a changeset over the
		// output: one block of the chain, resting on the block before or,
		// every chainRestEvery blocks and before the first, on the view it
		// was made over. A section that changed nothing adds nothing.
		if len(res.Changeset) > 0 {
			over := head
			if head.IsNil() || blocks >= chainRestEvery {
				if !head.IsNil() && head != on {
					// The head this rest cuts off stays in the history.
					cut = append(cut[:len(cut):len(cut)], head)
					if spine, err = st.PutBytes(ctx, idList(cut)); err != nil {
						return err
					}
				}
				over, blocks = on, 0
			}
			blk, err := chainBlock(res.Changeset, over)
			if err != nil {
				return fmt.Errorf("fold unit %d: chain block: %w", idx, err)
			}
			if head, err = st.PutBytes(ctx, blk); err != nil {
				return err
			}
			blocks++
		}
	}
	cur = ap.end
	if head.IsNil() {
		// Nothing has changed the job's input yet: the chain is that view
		// alone, whose listing is stored.
		head = cur
	}
	o.view, o.id, o.blocks, o.input, o.cut, o.spine = cur, head, blocks, input, cut, spine
	o.note(idx, writes, cleared)
	for _, p := range ap.paths {
		o.writer[p] = idx
		o.fresh = append(o.fresh, freshPath{unit: idx, path: p})
		if f.Record != "" {
			o.records[p] = f.Record
			if o.newRecords == nil {
				o.newRecords = map[string]string{}
			}
			o.newRecords[p] = f.Record
		}
	}
	if f.Record != "" {
		o.units[idx] = f.Record
		if o.newUnits == nil {
			o.newUnits = map[int]string{}
		}
		o.newUnits[idx] = f.Record
	}
	if f.Run != "" {
		// A pod whose unit and changeset match a fold from before runs
		// were named, with no record to say which pod that was: it may be
		// that fold's own run seen again after the upgrade, or a later
		// one. It has been folded either way, and is reported, once, as
		// what it is: a fold that may have been made twice, not one that
		// was.
		for i := range o.folds {
			if d := &o.folds[i]; d.BeforeRuns && d.Unit == idx && d.Changeset == f.Changeset {
				d.BeforeRuns = false
				o.rewrite = true // an earlier fold changed: the next is whole
				conflicts = append(conflicts, fmt.Sprintf("a run of unit %d may have been folded twice after an upgrade: a fold of it from before names no run and has no task record that can be believed, so this pod may be that same run or a later one; if it is the same, and another unit wrote the same paths in between, this unit's older write now stands", idx))
			}
		}
	}
	o.conflicts = append(o.conflicts, conflicts...)
	o.folded[idx]++
	o.count++
	f.Effects = map[string]string{}
	for p, did := range writes {
		f.Effects[p] = did
	}
	for c, did := range cleared {
		f.Effects[c] = did
	}
	o.folds = append(o.folds, f)
	o.newFolds++
	o.dirty = true
	return nil
}

// appliedFold is one fold applied to the output with nothing stored: each
// section's result and the view it was applied over, the output after it,
// what it changed in the output (view.Diff), and the file paths it names.
type appliedFold struct {
	results []*c4view.Applied
	bases   []c4.ID
	end     c4.ID
	changes []c4view.Change
	paths   []string
}

// applyFold applies a unit's changeset to the output cur, section by
// section, each against its own base, keeping the records it makes in
// memory: nothing is stored until the fold is known to be taken.
func applyFold(ctx context.Context, st *storeurl.Sharded, cur c4.ID, cs *c4view.Chain) (*appliedFold, error) {
	src := &overlay{base: c4view.StoreRecords(st), recs: map[c4.ID][]byte{}}
	ap := &appliedFold{}
	start := cur
	named := map[string]bool{}
	for _, sec := range cs.Sections {
		for _, p := range patchPaths(sec.Patch) {
			if !named[p] {
				named[p] = true
				ap.paths = append(ap.paths, p)
			}
		}
		res, err := c4view.ApplyPatchFrom(ctx, cur, sec.Base, sec.Patch, src)
		if err != nil {
			return nil, err
		}
		for _, r := range res.Records {
			src.recs[r.ID] = r.Data
		}
		ap.results = append(ap.results, res)
		ap.bases = append(ap.bases, cur)
		cur = res.ID
	}
	ap.end = cur
	if cur != start {
		changes, _, err := c4view.Diff(ctx, start, cur, src)
		if err != nil {
			return nil, err
		}
		ap.changes = changes
	}
	return ap, nil
}

// overlay reads records from base, and first from recs: the records a fold
// has made and not yet stored.
type overlay struct {
	base c4view.RecordSource
	recs map[c4.ID][]byte
}

func (s *overlay) Record(ctx context.Context, id c4.ID) ([]byte, error) {
	if b, ok := s.recs[id]; ok {
		return b, nil
	}
	return s.base.Record(ctx, id)
}

// removedIt is the effect of a removal of a file. It is a stored format:
// every fold's Effects keep it in the index, and the check reads a stored
// fold's removal by comparing with it. It must not change. A new wording
// would silently read every stored removal as a write. The other effect
// words are only shown, and may be reworded.
const removedIt = "removed it"

// effect is what one unit left at a path: the unit, and in words what it
// did there (what a refusal says).
type effect struct {
	unit int
	did  string
}

// effectsOf reads a fold's changes to the output as what it left at each
// file path (writes: an entry, or a removal) and each folder it removed or
// replaced whole (cleared). A folder's own line is never an effect: it
// changes because something under it did.
func effectsOf(changes []c4view.Change) (writes, cleared map[string]string) {
	writes, cleared = map[string]string{}, map[string]string{}
	for _, ch := range changes {
		switch ch.Op {
		case c4view.OpRemove:
			if strings.HasSuffix(ch.Path, "/") {
				cleared[ch.Path] = "removed the folder"
			} else {
				writes[ch.Path] = removedIt
			}
		case c4view.OpOpaque:
			cleared[ch.Path] = "replaced the folder"
		case c4view.OpAdd:
			if ch.Entry == nil || strings.HasSuffix(ch.Path, "/") {
				continue
			}
			writes[ch.Path] = didWrite(ch.Entry)
		}
	}
	return writes, cleared
}

// didWrite says what an entry is, as a refusal names it.
func didWrite(e *c4m.Entry) string {
	if c4view.IsLink(e) {
		return "wrote a link to " + e.Target
	}
	if c4view.IsExec(e) {
		return "wrote " + e.C4ID.String() + " (executable)"
	}
	return "wrote " + e.C4ID.String()
}

// parallelTo reports whether units a and b are parallel: two units, neither
// of which must succeed before the other. A unit's own folds (a retry, a
// yield, a reuse) are one writer.
func (o *output) parallelTo(a, b int) bool {
	if a == b {
		return false
	}
	if o.parallel == nil {
		return true
	}
	return o.parallel(a, b)
}

// conflictOf finds where unit idx's fold, with these effects, meets what a
// parallel unit left: a path both changed (an entry they wrote alike is no
// change, so no conflict), a path written under a folder the other removed
// or replaced, or a folder removed or replaced over what the other wrote
// under it. A removal under a folder the other removed is no conflict:
// either way round, the folder and the file are gone. The first by path is
// named.
func (o *output) conflictOf(idx int, writes, cleared map[string]string) *foldConflict {
	for _, p := range sortedKeys(writes) {
		if e, ok := o.effects[p]; ok && o.parallelTo(e.unit, idx) {
			return newConflict(p, idx, writes[p], e)
		}
		if writes[p] == removedIt {
			continue
		}
		// Each folder above p, shallowest first: the cost is p's depth.
		for i := 0; i < len(p); i++ {
			if p[i] != '/' {
				continue
			}
			if e, ok := o.cleared[p[:i+1]]; ok && o.parallelTo(e.unit, idx) {
				return newConflict(p[:i+1], idx, "wrote "+p+" under it", e)
			}
		}
	}
	for _, c := range sortedKeys(cleared) {
		// The lowest parallel unit that wrote under the folder is named.
		other, path := -1, ""
		for u, q := range o.under[c] {
			if o.parallelTo(u, idx) && (other < 0 || u < other) {
				other, path = u, q
			}
		}
		if other >= 0 {
			return newConflict(c, idx, cleared[c], effect{unit: other, did: "wrote " + path + " under it"})
		}
	}
	return nil
}

// note keeps what unit idx's fold left, for the folds after it, and
// indexes each write under every folder above it (a removal is not a
// write there: a removal under a folder another removed commutes).
func (o *output) note(idx int, writes, cleared map[string]string) {
	for p, did := range writes {
		o.effects[p] = effect{unit: idx, did: did}
		if did == removedIt {
			continue
		}
		for i := 0; i < len(p); i++ {
			if p[i] != '/' {
				continue
			}
			d := p[:i+1]
			if o.under[d] == nil {
				o.under[d] = map[int]string{}
			}
			if _, ok := o.under[d][idx]; !ok {
				o.under[d][idx] = p
			}
		}
	}
	for c, did := range cleared {
		o.cleared[c] = effect{unit: idx, did: did}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// foldConflict is a fold refused because its writes do not commute with a
// parallel unit's. It names both units alike, and the refused unit's
// changeset and task record, which stay in the store.
type foldConflict struct {
	Path              string
	Unit, Other       int
	Did, OtherDid     string
	Changeset, Record string
}

func newConflict(path string, idx int, did string, other effect) *foldConflict {
	return &foldConflict{Path: path, Unit: idx, Other: other.unit, Did: did, OtherDid: other.did}
}

func (c *foldConflict) Error() string {
	a, b := c.Other, c.Unit
	ad, bd := c.OtherDid, c.Did
	if a > b {
		a, b, ad, bd = b, a, bd, ad
	}
	record := "no task record"
	if c.Record != "" {
		record = "task record " + c.Record
	}
	return fmt.Sprintf("%s: units %d and %d run in parallel and their writes do not commute (unit %d %s; unit %d %s), so the job's output cannot hold both; unit %d's changeset %s (%s) is kept in the store and is not in the output. Parallel units must write different paths, or one must run after the other",
		c.Path, a, b, a, ad, b, bd, c.Unit, c.Changeset, record)
}

// refoldOutput rebuilds the job's output from its fold log without the
// changesets of its superseded units: a new chain, each fold again a
// changeset over the output before it. It reports false when it must be
// tried again (the store is unreachable).
func (q *Queue) refoldOutput(ctx context.Context, v *view) bool {
	m := v.mem
	if q.Stores == nil {
		return true
	}
	st, err := q.Stores(ctx, v.project)
	if err != nil {
		q.Log.Error(err, "open store for refold", "job", v.key)
		return false
	}
	if st == nil {
		return true
	}
	if err := q.loadOutput(ctx, st, v); err != nil {
		return q.foldFailed(v, -1, "load output", err)
	}
	drop := false
	for _, f := range m.out.folds {
		drop = drop || m.superseded[f.Unit]
	}
	if !drop {
		return true
	}
	o := newOutput()
	// The history so far stays the job's: the old chain's head joins what
	// earlier rests cut off, and the rebuilt chain starts from the input.
	o.cut = m.out.cut[:len(m.out.cut):len(m.out.cut)]
	if !m.out.id.IsNil() && m.out.id != m.out.view && m.out.id != m.out.input {
		o.cut = append(o.cut, m.out.id)
	}
	if len(o.cut) > 0 {
		if o.spine, err = st.PutBytes(ctx, idList(o.cut)); err != nil {
			q.Log.Error(err, "refold", "job", v.key)
			return false
		}
	}
	o.input = m.out.input
	o.parallel = m.out.parallel
	o.refused, o.newRefused = m.out.refused, len(m.out.refused) // the rebuilt index is stored whole
	o.replay = true                                             // each was taken once: a conflict among them is reported
	defer func() { o.replay = false }()
	for _, f := range m.out.folds {
		if m.superseded[f.Unit] {
			continue
		}
		if err := q.fold(ctx, st, o, f); err != nil {
			q.Log.Error(err, "refold", "job", v.key, "unit", f.Unit)
			if v.foldWait == "" {
				v.foldWait = fmt.Sprintf("unit %d, rebuilding the output without superseded units: %v", f.Unit, err)
			}
			return false
		}
	}
	if o.view.IsNil() && !m.out.view.IsNil() {
		// Every fold was superseded: the output is the job's input view,
		// and its chain is that view alone. The input is the one the index
		// kept, or the old output itself where no fold had changed it.
		base := m.out.input
		if base.IsNil() {
			base = m.out.view // no fold had changed it
		}
		o.id, o.view, o.input = base, base, base
	}
	q.Log.Info("refolded", "job", v.key, "from", m.out.view.String(), "to", o.view.String(), "folds", len(o.folds))
	o.dirty = true
	o.fresh = nil // written before, not news
	m.out = o
	return true
}

// loadOutput restores the output's chain and index after a restart, once.
func (q *Queue) loadOutput(ctx context.Context, st *storeurl.Sharded, v *view) error {
	m := v.mem
	m.out.parallel = parallelOf(m.plan)
	if m.outLoad != "" {
		if err := m.out.load(st, m.outLoad, m.outView); err != nil {
			return err
		}
		m.outLoad, m.outView = "", ""
	}
	if m.outIndex != "" {
		if m.outRuns == nil {
			m.outRuns = map[string]recordRun{}
		}
		says, err := m.out.loadIndex(ctx, st, m.outIndex, v.key, q.Roots, m.outRuns, &q.recordReads)
		if err != nil {
			return err
		}
		// What each unit left, from the effects the fold log recorded, so
		// a fold after the restart is checked against every fold before it.
		m.out.replayEffects(m.superseded)
		m.out.conflicts = append(m.out.conflicts, says...)
		m.outIndex, m.outRuns = "", nil
	}
	return nil
}

// replayEffects rebuilds what each unit left in the output (effects,
// cleared) from the effects each fold recorded in the log, reading nothing
// more: its cost is what the job changed. A conflict among folds already
// taken is reported, not refused. Folds from before effects were recorded
// are said, and later folds are not checked against them.
func (o *output) replayEffects(superseded map[int]bool) {
	o.effects, o.cleared, o.under = map[string]effect{}, map[string]effect{}, map[string]map[int]string{}
	unknown := 0
	for _, f := range o.folds {
		if superseded[f.Unit] {
			continue
		}
		if f.Effects == nil {
			unknown++
			continue
		}
		writes, cleared := map[string]string{}, map[string]string{}
		for p, did := range f.Effects {
			if strings.HasSuffix(p, "/") {
				cleared[p] = did
			} else {
				writes[p] = did
			}
		}
		if c := o.conflictOf(f.Unit, writes, cleared); c != nil {
			c.Changeset, c.Record = f.Changeset, f.Record
			o.conflicts = append(o.conflicts, "found among folds already taken: "+c.Error())
		}
		o.note(f.Unit, writes, cleared)
	}
	if unknown > 0 {
		o.conflicts = append(o.conflicts, fmt.Sprintf("%d folds from before this build record no effects: later folds are not checked against what they wrote", unknown))
	}
}

// parallelOf reports, for a job's unit graph, whether two units are
// parallel: neither is upstream of the other through After (DESIGN 10.6),
// taken transitively. It keeps nothing between questions (ordered).
func parallelOf(plan *class.Plan) func(a, b int) bool {
	if plan == nil {
		return nil
	}
	units := plan.Units
	return func(a, b int) bool { return !ordered(units, a, b) }
}

// ordered reports whether one of units a and b is upstream of the other,
// searching up through After from both at once, one step from each in
// turn, and stopping as soon as either side reaches the other: the step
// before is found at once, so a chain of N steps asked about each pair of
// neighbours costs N, not N squared. What a search visits is dropped when
// it ends. An After naming no unit of the plan is passed over.
func ordered(units []class.Unit, a, b int) bool {
	type side struct {
		target int
		stack  []int
		seen   map[int]bool
	}
	sides := [2]*side{
		{target: a, stack: []int{b}, seen: map[int]bool{b: true}},
		{target: b, stack: []int{a}, seen: map[int]bool{a: true}},
	}
	for len(sides[0].stack) > 0 || len(sides[1].stack) > 0 {
		for _, s := range sides {
			if len(s.stack) == 0 {
				continue
			}
			i := s.stack[len(s.stack)-1]
			s.stack = s.stack[:len(s.stack)-1]
			if i < 0 || i >= len(units) {
				continue
			}
			for _, up := range units[i].After {
				if up == s.target {
					return true
				}
				if !s.seen[up] {
					s.seen[up] = true
					s.stack = append(s.stack, up)
				}
			}
		}
	}
	return false
}

// patchPaths lists the file paths a patch writes or removes.
func patchPaths(m *c4m.Manifest) []string {
	var out, stack []string
	for _, e := range m.Entries {
		if e.Depth < len(stack) {
			stack = stack[:e.Depth]
		}
		if e.IsDir() {
			stack = append(stack[:e.Depth], strings.TrimSuffix(e.Name, "/"))
			continue
		}
		out = append(out, strings.Join(append(append([]string(nil), stack...), e.Name), "/"))
	}
	return out
}
