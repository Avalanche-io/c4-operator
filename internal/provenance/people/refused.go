package people

import (
	"crypto/x509"
	"encoding/json"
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
