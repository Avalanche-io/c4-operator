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
	"github.com/Avalanche-io/c4/store"
)

// A chain whose section names a state other than the one the sections
// before it make is not resolved: a changeset made over the base, put
// after a head that has moved on, is a patch for another state.
func TestAChainSectionNamingAnotherStateIsNotResolved(t *testing.T) {
	chain, views, ram := buildChain(t, 7, 4)
	ch, _ := ReadChain(chain)
	if len(ch.Sections) < 2 {
		t.Fatalf("the history made %d sections; the case needs two", len(ch.Sections))
	}
	other := Edit{Path: "elsewhere.txt", Entry: FileEntry("", 1, c4.Identify(strings.NewReader("e")), false)}
	applied, err := Apply(context.Background(), ch.Base, []Edit{other}, StoreRecords(ram))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range applied.Records {
		putBytes(t, ram, r.ID, r.Data)
	}
	// The chain as written resolves.
	if _, err := FromBytes(chain, ram, Filter{}); err != nil {
		t.Fatalf("the chain as written: %v", err)
	}
	wrong := append(append([]byte(nil), chain...), applied.Changeset...)
	r, err := FromBytes(wrong, ram, Filter{})
	if err == nil {
		t.Fatalf("a chain resolved to %s with a section that names %s after %s", r.View().ID, ch.Base, views[len(views)-1])
	}
	head := views[len(views)-1]
	for _, want := range []string{head.String(), ch.Base.String()} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not name %s: %v", want, err)
		}
	}
	// Stored and named by its ID, as a Materialization's source is, the
	// same.
	id := c4.Identify(bytes.NewReader(wrong))
	putBytes(t, ram, id, wrong)
	if _, err := FromID(id, ram, Filter{}); err == nil {
		t.Fatal("the stored chain resolved")
	}
	// Under a filter too: what the view shows does not decide what the
	// chain says.
	f, _ := NewFilter([]string{"elsewhere.txt"})
	if _, err := FromBytes(wrong, ram, f); err == nil {
		t.Fatal("the chain resolved under a filter")
	}
}

// root-id/chain-two.c4m was assembled from the c4m library's changesets,
// whose lines keep h.txt's mode (-rw-r--r--), under boundaries that name
// the view (mode null). No writer here makes that: the emitter projects.
// Its second boundary names a state its first section does not make, so
// it is refused, as core's reader refuses it from 1.0.28. Its twin, the
// same two files added by this package's own emitter, resolves, and its
// boundary is the very ID chain-two names.
func TestChainTwoIsRefusedAndTheEmittersTwinResolves(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "root-id", "chain-two.c4m"))
	if err != nil {
		t.Fatal(err)
	}
	ram := store.NewRAM()
	putBytes(t, ram, EmptyID(), nil)
	if _, err := FromBytes(data, ram, Filter{}); err == nil {
		t.Fatal("chain-two resolved")
	}

	secs, err := c4m.DecodePatchChain(bytes.NewReader(data))
	if err != nil || len(secs) != 2 {
		t.Fatalf("chain-two reads as %d sections (%v)", len(secs), err)
	}
	cur := EmptyID()
	var twin []byte
	var heads []c4.ID
	for _, sec := range secs {
		var edits []Edit
		for _, e := range sec.Entries {
			edits = append(edits, Edit{Path: e.Name, Entry: FileEntry("", e.Size, e.C4ID, false)})
		}
		applied, err := Apply(context.Background(), cur, edits, StoreRecords(ram))
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range applied.Records {
			putBytes(t, ram, r.ID, r.Data)
		}
		twin = append(twin, applied.Changeset...)
		cur = applied.ID
		heads = append(heads, cur)
	}
	if secs[1].BaseID != heads[0] {
		t.Fatalf("chain-two names %s before its second section; the emitter makes %s", secs[1].BaseID, heads[0])
	}
	r, err := FromBytes(twin, ram, Filter{})
	if err != nil {
		t.Fatalf("the emitter's twin: %v", err)
	}
	if r.View().ID != heads[1] {
		t.Fatalf("the twin resolves to %s, want %s", r.View().ID, heads[1])
	}
}

// A chain the c4 tools write over a stored description names that
// description's states, dates and modes included, not views. It resolves,
// and one of its patches put after another state is refused.
func TestADatedChainNamesItsDescriptions(t *testing.T) {
	at := time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC)
	file := func(name, body string, when time.Time) *c4m.Entry {
		return &c4m.Entry{Name: name, Mode: 0o644, Timestamp: when, Size: int64(len(body)), C4ID: c4.Identify(strings.NewReader(body))}
	}
	state := func(entries ...*c4m.Entry) *c4m.Manifest {
		m := c4m.NewManifest()
		for _, e := range entries {
			m.AddEntry(e)
		}
		return m
	}
	m0 := state(file("a.txt", "a", at))
	m1 := state(file("a.txt", "a", at), file("b.txt", "b", at.Add(time.Hour)))
	m2 := state(file("a.txt", "a", at), file("b.txt", "b2", at.Add(2*time.Hour)))

	ram := store.NewRAM()
	var base bytes.Buffer
	if err := m0.WriteCanonical(&base); err != nil {
		t.Fatal(err)
	}
	if c4.Identify(bytes.NewReader(base.Bytes())) != m0.ComputeC4ID() {
		t.Fatal("the stored base does not hash to its description's ID")
	}
	putBytes(t, ram, m0.ComputeC4ID(), base.Bytes())
	section := func(over c4.ID, from, to *c4m.Manifest) []byte {
		t.Helper()
		cs, err := EncodeChangeset(over, c4m.PatchDiff(from, to).Patch)
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}
	first := section(m0.ComputeC4ID(), m0, m1)

	good := append(append([]byte(nil), first...), section(m1.ComputeC4ID(), m1, m2)...)
	r, err := FromBytes(good, ram, Filter{})
	if err != nil {
		t.Fatalf("a dated chain: %v", err)
	}
	if r.RootID != m2.ComputeC4ID() {
		t.Fatalf("the dated chain resolves to %s, want %s", r.RootID, m2.ComputeC4ID())
	}

	// The second patch, made from m1, labelled as over m0.
	bad := append(append([]byte(nil), first...), section(m0.ComputeC4ID(), m1, m2)...)
	if _, err := FromBytes(bad, ram, Filter{}); err == nil {
		t.Fatal("a patch made for m1 resolved after a section that names m0")
	}
}
