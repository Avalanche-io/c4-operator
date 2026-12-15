package farmbook_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance/people"
	"github.com/Avalanche-io/c4-operator/internal/provenance/provtest"
)

// filled is the page with each refused entry's bytes from the store, and
// a control entry's record, as the HUD serves them.
func (r *rig) filled(p *farmbook.Page) *farmbook.Page {
	r.t.Helper()
	for k, pe := range p.Refused {
		raw, err := r.store.Get(r.ctx, pe.ID)
		if err != nil {
			continue
		}
		p.Refused[k].Entry = raw
		var e farmbook.Entry
		if json.Unmarshal(raw, &e) == nil && e.Record != "" {
			if rec, err := r.store.Get(r.ctx, e.Record); err == nil {
				p.Refused[k].Record = rec
			}
		}
	}
	return p
}

// A page carries each entry its segments refused, as stored, under its
// submission; who made it is not said but recomputed by each reader from
// the bytes (people.RefusedBy). A reader takes a refused entry only if a
// segment of the page refuses that submission, its bytes hash to it, and
// the record given is the one it cites.
func TestARefusedEntryIsCheckedAndItsAuthorRecomputed(t *testing.T) {
	r := newRig(t)
	// Proven: a record booked twice, refused as booked the second time.
	rec := r.control(r.hud, "bind", "deploymentbinding:farm", map[string]any{"owner": "noor", "to": "studio/*"}, r.now)
	r.book(rec, nil)
	r.seal()
	again := r.book(rec, nil)
	// Not proven: an entry naming dana whose record was never stored.
	forged := r.book(r.control(r.hud, "grant", "submitgrant:saltmarsh/dana-flow", grantChange("dana", r.now.Add(time.Hour)), r.now), func(e *farmbook.Entry) {
		e.Record = provtest.ID("a record no one stored")
	})
	r.now = r.now.Add(time.Minute)
	if res := r.seal(); len(res.Refused) != 2 {
		t.Fatalf("refused %+v, want the second booking and the forged entry", res.Refused)
	}
	p := r.filled(r.page(0))
	last, fresh, err := farmbook.CheckPageRefusals(r.farm.ID, r.farm.Roots, farmbook.LastHead{}, p)
	if err != nil || fresh[again].Reason != farmbook.ReasonBooked || fresh[forged].Reason != farmbook.ReasonRecordGone {
		t.Fatalf("the page: %v, refusals %+v", err, fresh)
	}
	for _, pe := range p.Refused {
		names, proven := people.RefusedBy(r.farm.ID, r.farm.Roots, pe)
		switch pe.ID {
		case again:
			if !proven || !slices.Contains(names, "dana") || !slices.Contains(names, "noor") {
				t.Errorf("the second booking: names %v, proven %v; want dana and noor, proven by the record", names, proven)
			}
		case forged:
			if proven || !slices.Contains(names, "dana") {
				t.Errorf("the forged entry: names %v, proven %v; want dana, not proven", names, proven)
			}
		}
	}

	// The head a client has: its refusals may be given again, and none is
	// fresh.
	if _, fresh, err := farmbook.CheckPageRefusals(r.farm.ID, r.farm.Roots, last, r.filled(r.page(last.Position))); err != nil || len(fresh) != 0 {
		t.Errorf("read again from the head: %v, fresh %+v", err, fresh)
	}

	for what, tamper := range map[string]func(p *farmbook.Page){
		"bytes that aren't the submission's": func(p *farmbook.Page) { p.Refused[0].Entry = p.Refused[1].Entry },
		"a submission no segment refuses":    func(p *farmbook.Page) { p.Refused[0].ID = provtest.ID("never refused") },
		"a record the entry doesn't cite":    func(p *farmbook.Page) { p.Refused[0].Record = []byte(`{"not":"its record"}`) },
	} {
		p := r.filled(r.page(0))
		tamper(p)
		if _, _, err := farmbook.CheckPageRefusals(r.farm.ID, r.farm.Roots, farmbook.LastHead{}, p); !errors.Is(err, farmbook.ErrBook) {
			t.Errorf("a page with %s: %v, want it refused", what, err)
		}
	}
}
