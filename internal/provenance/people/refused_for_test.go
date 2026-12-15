package people_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/provenance/people"
)

// failOnce is the book's store with one read of each id in fail failing
// as a server's error does.
type failOnce struct {
	*farmbook.MemoryStore
	mu   sync.Mutex
	fail map[string]bool
}

func (f *failOnce) Get(ctx context.Context, id string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail[id] {
		delete(f.fail, id)
		return nil, fmt.Errorf("get %.16s: 503 Service Unavailable", id)
	}
	return f.MemoryStore.Get(ctx, id)
}

// A read RefusedFor makes that fails (the refused entry, the record a
// control entry cites, a people's entry's private part) fails the answer,
// marked unread, and the next answer carries the entry as it is: left out,
// or read as unproven, its author would be told wrongly for good.
func TestAFailedReadOfARefusedEntryFailsThePage(t *testing.T) {
	b := inBook(studio(t), nil)
	ctx := context.Background()
	w := &farmbook.Writer{Store: b.store, Pointer: b.ptr}

	// dana's device entry, sealed, then written again: refused as booked,
	// signed by the issuer, so proven; it has a private part.
	b.signIn(newDev(t), "dana", danaSub)
	st, _ := b.ptr.Read(ctx)
	var device string
	var private string
	for _, sub := range st.Pending {
		raw, _ := b.store.Get(ctx, sub)
		var e people.Entry
		json.Unmarshal(raw, &e)
		if e.Kind == people.KindDevice {
			device, private = sub, e.Private
		}
	}
	if device == "" || private == "" {
		t.Fatalf("no device entry with a private part pending")
	}
	b.seal()
	raw, _ := b.store.Get(ctx, device)
	if ids, err := w.Append(ctx, farmbook.Submission{Entry: json.RawMessage(raw)}); err != nil || ids[0] != device {
		t.Fatalf("written again: %v %v", ids, err)
	}
	// A grant the HUD signed, booked, then booked again: proven by its
	// record.
	hud, err := provenance.NewSigner(ctx, provenance.LocalIssuer(b.farm.CA, provenance.ComponentIdentity("hud"), 48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	pred := map[string]any{"actor": "dana", "authenticated": "SSO proxy", "via": "hud", "authorization": "SubjectAccessReview",
		"action": "grant", "target": "submitgrant:saltmarsh/dana-flow",
		"change": map[string]any{"person": "dana", "tracker": "flow", "pools": []string{"render"}, "until": b.now.Add(time.Hour)}}
	rec, err := provenance.SignStatement(ctx, hud, provenance.PredicateControl,
		[]provenance.Subject{{Name: "submitgrant:saltmarsh/dana-flow", Digest: map[string]string{"sha256": strings.Repeat("0", 64)}}}, pred, b.now)
	if err != nil {
		t.Fatal(err)
	}
	ce, err := farmbook.ControlEntry(rec, b.now)
	if err != nil {
		t.Fatal(err)
	}
	w.Append(ctx, farmbook.Submission{Entry: ce, Record: rec})
	b.now = b.now.Add(time.Minute)
	b.seal()
	cids, _ := w.Append(ctx, farmbook.Submission{Entry: ce, Record: rec})
	b.now = b.now.Add(time.Minute)
	b.seal()
	v, err := (&farmbook.Reader{Farm: b.farm.ID, Roots: b.farm.Roots, Store: b.store, Pointer: b.ptr, Own: b.own}).View(ctx, b.now)
	if err != nil {
		t.Fatal(err)
	}
	refused := farmbook.NewPage(v, 0, 1000).Refused
	if len(refused) != 2 {
		t.Fatalf("the page refuses %+v, want the device entry and the grant, each booked again", refused)
	}
	sees := func(p string) bool { return p == "dana" }

	for what, id := range map[string]string{"the refused entry": device, "the record it cites": ce.Record, "its private part": private} {
		u := &failOnce{MemoryStore: b.store, fail: map[string]bool{id: true}}
		if _, err := people.RefusedFor(ctx, u, b.farm.ID, b.farm.Roots, append([]farmbook.PageEntry(nil), refused...), sees); !errors.Is(err, farmbook.ErrUnread) {
			t.Errorf("one failed read of %s: %v, want the answer failed as unread", what, err)
		}
		got, err := people.RefusedFor(ctx, u, b.farm.ID, b.farm.Roots, append([]farmbook.PageEntry(nil), refused...), sees)
		if err != nil {
			t.Fatalf("the next answer, after %s: %v", what, err)
		}
		byID := map[string]farmbook.PageEntry{}
		for _, pe := range got {
			byID[pe.ID] = pe
		}
		if pe, ok := byID[device]; !ok || len(pe.Private) == 0 {
			t.Errorf("after %s: the device entry %+v, want it with its private part, which dana may read", what, pe)
		}
		if pe, ok := byID[cids[0]]; !ok || len(pe.Record) == 0 {
			t.Errorf("after %s: the grant %+v, want it with its record", what, ok)
		} else if _, proven := people.RefusedBy(b.farm.ID, b.farm.Roots, pe); !proven {
			t.Errorf("after %s: the grant reads as not proven", what)
		}
	}
}
