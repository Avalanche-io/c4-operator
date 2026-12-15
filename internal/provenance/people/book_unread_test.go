package people_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance/people"
)

// failsOnce is the book's store with one read of each id in fail failing
// as a server's error does.
type failsOnce struct {
	*farmbook.MemoryStore
	mu   sync.Mutex
	fail map[string]bool
}

func (f *failsOnce) Get(ctx context.Context, id string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail[id] {
		delete(f.fail, id)
		return nil, fmt.Errorf("get %.16s: 503 Service Unavailable", id)
	}
	return f.MemoryStore.Get(ctx, id)
}

// A read the issuer's checker makes at the seal (an entry's record, its
// private part) that fails refuses nothing: the person's new device stays
// pending and is sealed at the next seal. Before, one failed read refused
// it for good as rejected.
func TestAFailedReadRefusesNoPersonsEntry(t *testing.T) {
	for _, what := range []string{"its record", "its private part"} {
		t.Run(what, func(t *testing.T) {
			b := inBook(studio(t), nil)
			ctx := context.Background()
			b.signIn(newDev(t), "dana", danaSub)
			st, err := b.ptr.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// The sign-in's device entry: the one with a record and a
			// private part.
			var sub string
			var e people.Entry
			for _, p := range st.Pending {
				raw, err := b.store.Get(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				var pe people.Entry
				if err := json.Unmarshal(raw, &pe); err != nil {
					t.Fatal(err)
				}
				if pe.Kind == people.KindDevice {
					sub, e = p, pe
				}
			}
			if sub == "" {
				t.Fatalf("no device entry pending among %d", len(st.Pending))
			}
			id := e.Record
			if what == "its private part" {
				id = e.Private
			}
			if id == "" {
				t.Fatalf("the device entry has no %s: %+v", what, e)
			}
			u := &failsOnce{MemoryStore: b.store, fail: map[string]bool{id: true}}
			signer := b.sealer.Signer
			b.sealer = &farmbook.Sealer{Farm: b.farm.ID, Roots: b.farm.Roots, Store: u, Pointer: b.ptr, Own: b.own, Signer: signer, Log: logr.Discard(),
				Now: func() time.Time { return b.now },
				Checkers: func() []farmbook.Checker {
					return []farmbook.Checker{people.NewBookChecker(b.farm.ID, b.farm.Roots, u),
						&farmbook.ControlChecker{Farm: b.farm.ID, Roots: b.farm.Roots, Store: u}}
				}}
			res := b.seal()
			if res == nil || len(res.Refused) != 0 || res.Unread == nil || res.Unread.Submission != sub {
				t.Fatalf("one failed read of %s: %+v, want nothing refused and the entry named as unread", what, res)
			}
			if st, _ := b.ptr.Read(ctx); len(st.Pending) == 0 || st.Pending[0] != sub {
				t.Errorf("pending %v, want the entry still there, first", st.Pending)
			}
			b.now = b.now.Add(time.Minute)
			res = b.seal()
			if res == nil || len(res.Refused) != 0 || res.Unread != nil {
				t.Fatalf("the next seal: %+v", res)
			}
			devs, err := b.index.DevicesAt(ctx, b.sealedAt(), b.now)
			if err != nil || countPerson(devs, "dana") != 1 {
				t.Errorf("dana's devices once sealed: %d, %v", countPerson(devs, "dana"), err)
			}
		})
	}
}
