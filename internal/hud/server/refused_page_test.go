package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/provenance/people"
)

// The page carries the entries its segments refused, as stored, to a
// reader who may see each: one whose author is proven as a sealed entry
// of its kind is shown (a control entry to every reader, with the record
// it cites), and one whose author is not proven only to the person it
// names and the farm's admins, and without the bytes of whatever its
// record field names. Every page still checks.
func TestARefusedEntryGoesToWhoMaySeeIt(t *testing.T) {
	b := newBookHUD(t)
	signsIn(b.s) // a bearer token is dana's
	b.s.SinglePerson = "noor"
	ctx := context.Background()
	now := time.Now().UTC()
	grant := func(person string) []byte {
		pred := map[string]any{"actor": person, "authenticated": "SSO proxy", "via": "hud", "authorization": "SubjectAccessReview",
			"action": "grant", "target": "submitgrant:saltmarsh/" + person + "-flow",
			"change": map[string]any{"person": person, "tracker": "flow", "pools": []string{"render"}, "until": now.Add(time.Hour)}}
		rec, err := provenance.SignStatement(ctx, b.s.Signer, provenance.PredicateControl,
			[]provenance.Subject{{Name: "submitgrant:saltmarsh/" + person + "-flow", Digest: map[string]string{"sha256": strings.Repeat("0", 64)}}}, pred, now)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	book := func(rec []byte, edit func(*farmbook.Entry)) string {
		e, err := farmbook.ControlEntry(rec, now)
		if err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			edit(e)
		}
		ids, err := b.s.FarmBook.Append(ctx, farmbook.Submission{Entry: e, Record: rec})
		if err != nil {
			t.Fatal(err)
		}
		return ids[0]
	}
	// noor's grant, booked; booked again, refused with its author proven.
	rec := grant("noor")
	book(rec, nil)
	b.seal(t)
	proven := book(rec, nil)
	// An entry in dana's name citing an object the store holds (noor's
	// record), which doesn't prove it: not proven, and served without
	// that object's bytes.
	forged := book(grant("dana"), func(e *farmbook.Entry) { e.Record = c4id(rec) })
	if res := b.seal(t); len(res.Refused) != 2 {
		t.Fatalf("refused %+v", res.Refused)
	}

	read := func(who string, headers map[string]string, query string) map[string]bool {
		t.Helper()
		p := b.page(t, 0, query, headers)
		if _, err := farmbook.CheckPage(b.farm, b.roots, farmbook.LastHead{}, p); err != nil {
			t.Errorf("%s's page doesn't check: %v", who, err)
		}
		got := map[string]bool{}
		for _, pe := range p.Refused {
			got[pe.ID] = true
			if pe.ID == proven && len(pe.Record) == 0 {
				t.Errorf("%s: the proven control entry comes without the record it cites", who)
			}
			if pe.ID == forged && len(pe.Record) != 0 {
				t.Errorf("%s: an entry not proven comes with the bytes of the object it cites", who)
			}
		}
		return got
	}
	installer := map[string]string{InstallerHeader: testInstallerToken}
	if got := read("dana", map[string]string{"Authorization": "Bearer dana-token"}, ""); !got[proven] || !got[forged] {
		t.Errorf("dana reads %v: want the proven refusal and the one in her name", got)
	}
	if got := read("noor", installer, "&as=wrangler"); !got[proven] || got[forged] {
		t.Errorf("noor reads %v: want the proven refusal, and not the one in dana's name", got)
	}
	b.s.People = &people.Issuer{Admin: func(_ context.Context, p string) bool { return p == "noor" }}
	if got := read("noor, an admin", installer, "&as=wrangler"); !got[proven] || !got[forged] {
		t.Errorf("noor as an admin reads %v: want both", got)
	}
}
