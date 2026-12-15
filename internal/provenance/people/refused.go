package people

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
)

// RefusedBy is who a refused entry of a farm book page names (its person
// and who acted, once each) and whether that is proven, checked here from
// the entry's own bytes, never taken from the page. A people's entry is
// proven when the people's issuer's signature in it verifies. A control
// entry is proven when the control record it cites, given beside it,
// verifies as the queue checks one (the HUD's, this farm's) and names the
// same act, person and actor. Anything else is only a name someone wrote:
// "an act in your name", never "your act".
func RefusedBy(farm string, roots *x509.CertPool, pe farmbook.PageEntry) (names []string, proven bool) {
	var head struct {
		Kind string `json:"kind"`
	}
	if len(pe.Entry) == 0 || json.Unmarshal(pe.Entry, &head) != nil {
		return nil, false
	}
	add := func(n string) {
		for _, m := range names {
			if m == n {
				return
			}
		}
		if n != "" {
			names = append(names, n)
		}
	}
	if head.Kind == farmbook.KindControl {
		var e farmbook.Entry
		if json.Unmarshal(pe.Entry, &e) != nil {
			return nil, false
		}
		add(e.By)
		add(e.Person)
		return names, controlProven(farm, roots, &e, pe.Record)
	}
	var e Entry
	if json.Unmarshal(pe.Entry, &e) != nil {
		return nil, false
	}
	add(e.Person)
	add(e.By)
	_, _, err := (&Index{Farm: farm, Roots: roots}).checkSig(&e)
	return names, err == nil
}

// controlProven reports whether record is the control record e cites, the
// HUD's, this farm's, verified, and names e's act, subject, person and
// actor.
func controlProven(farm string, roots *x509.CertPool, e *farmbook.Entry, record []byte) bool {
	if len(record) == 0 || e.Record == "" || c4id(record) != e.Record {
		return false
	}
	v, err := provenance.VerifyBundle(record, roots)
	if err != nil || v.PredicateType != provenance.PredicateControl || provenance.CheckSigner(v) != nil || v.Farm != farm {
		return false
	}
	want, err := farmbook.ControlEntry(record, time.Time{})
	if err != nil {
		return false
	}
	return want.Act == e.Act && want.Subject == e.Subject && want.Person == e.Person && want.By == e.By
}

// RefusedFor is a farm book page's refused entries, read from the book's
// store, as a reader who sees those sees returns true for may see them
// (the HUD's GET /book/farm): one whose author is not proven (RefusedBy)
// only to a person it names and the farm's admins, since a name someone
// wrote, shown to the whole farm, reads as an accusation; a proven one as
// a sealed entry of its kind is (a control entry to every reader, a
// people's entry with its private part redacted). A refused control entry
// carries the record it cites only when that record verifies as the
// entry's (the entry is proven). An entry the store says it doesn't hold
// is left out (its refusal is in its segment), and a record it doesn't
// hold leaves its entry unproven, which it is. A read that fails any
// other way fails the whole answer, marked farmbook.Unread, so the reader
// reads again: left out or read as unproven, it would be told wrongly for
// good, since a client hears of a segment's refusals once. The store is
// read at most three times per refused entry, within the page's limit.
func RefusedFor(ctx context.Context, st farmbook.Store, farm string, roots *x509.CertPool, refused []farmbook.PageEntry, sees func(string) bool) ([]farmbook.PageEntry, error) {
	absent := func(err error) bool { return errors.Is(err, farmbook.ErrNotFound) || errors.Is(err, ErrNotFound) }
	out := []farmbook.PageEntry{}
	for _, pe := range refused {
		raw, err := st.Get(ctx, pe.ID)
		if absent(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("refused entry %.16s: %w", pe.ID, unread(err))
		}
		pe.Entry = raw
		var head struct {
			Kind   string `json:"kind"`
			Record string `json:"record"`
		}
		json.Unmarshal(raw, &head)
		control := head.Kind == farmbook.KindControl
		if control && head.Record != "" {
			rec, err := st.Get(ctx, head.Record)
			switch {
			case err == nil:
				pe.Record = rec
			case !absent(err):
				return nil, fmt.Errorf("the record refused entry %.16s cites: %w", pe.ID, unread(err))
			}
		}
		names, proven := RefusedBy(farm, roots, pe)
		if !proven && !slices.ContainsFunc(names, sees) {
			continue
		}
		if !proven {
			// Its record field is whatever its writer chose: the bytes of
			// whatever it names are no use to a reader (they didn't
			// verify as its record here, and won't there) and not theirs
			// to have.
			pe.Record = nil
		}
		if proven && !control {
			private, red, err := Private(ctx, st, raw, sees)
			if err != nil {
				return nil, fmt.Errorf("refused entry %.16s: %w", pe.ID, unread(err))
			}
			if slices.Contains(red, farmbook.RedactedEntry) {
				continue
			}
			pe.Private, pe.Redacted = private, red
		}
		out = append(out, pe)
	}
	return out, nil
}
