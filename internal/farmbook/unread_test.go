package farmbook_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
)

// unreliable is the book's store with reads that fail: fail[id] times
// with a server's error (a 503, a deadline), or for good as absent.
type unreliable struct {
	*farmbook.MemoryStore
	mu     sync.Mutex
	fail   map[string]int
	absent map[string]bool
}

var errServer = errors.New("503 Service Unavailable")

func (u *unreliable) Get(ctx context.Context, id string) ([]byte, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.absent[id] {
		return nil, fmt.Errorf("%w: %.16s", farmbook.ErrNotFound, id)
	}
	if u.fail[id] > 0 {
		u.fail[id]--
		return nil, fmt.Errorf("get %.16s: %w", id, errServer)
	}
	return u.MemoryStore.Get(ctx, id)
}

// sealerOver is the rig's sealer, reading the book's store through st.
func sealerOver(r *rig, st farmbook.Store) *farmbook.Sealer {
	return &farmbook.Sealer{Farm: r.farm.ID, Roots: r.farm.Roots, Store: st, Pointer: r.ptr, Own: r.own, Signer: r.queue, Log: logr.Discard(),
		Now: func() time.Time { return r.now },
		Checkers: func() []farmbook.Checker {
			return []farmbook.Checker{&farmbook.ControlChecker{Farm: r.farm.ID, Roots: r.farm.Roots, Store: st}, &deviceChecker{}}
		}}
}

func unreliableRig(t *testing.T) (*rig, *unreliable) {
	r := newRig(t)
	u := &unreliable{MemoryStore: r.store, fail: map[string]int{}, absent: map[string]bool{}}
	r.sealer = sealerOver(r, u)
	return r, u
}

func pending(r *rig) []string {
	r.t.Helper()
	st, err := r.ptr.Read(r.ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	return st.Pending
}

// A read of the book's store that fails, as S3 does on a 503 or a
// deadline, is no answer that the object is absent: it refuses nothing.
// The entry stays pending, the seal says it could not read it and why,
// and the next seal takes it. Before, one failed read refused a person's
// act for good, signed into the segment, and nobody was told.
func TestAFailedReadRefusesNothing(t *testing.T) {
	for _, what := range []string{"the pending entry", "the control record it cites"} {
		t.Run(what, func(t *testing.T) {
			r, u := unreliableRig(t)
			rec := r.control(r.hud, "grant", "submitgrant:saltmarsh/dana-flow", grantChange("dana", r.now.Add(30*24*time.Hour)), r.now)
			sub := r.book(rec, nil)
			e, err := farmbook.ControlEntry(rec, r.now)
			if err != nil {
				t.Fatal(err)
			}
			if what == "the pending entry" {
				u.fail[sub] = 1
			} else {
				u.fail[e.Record] = 1
			}
			res := r.seal()
			if res == nil || len(res.Refused) != 0 {
				t.Fatalf("one failed read: result %+v, want nothing refused", res)
			}
			if res.Unread == nil || res.Unread.Submission != sub || res.Unread.Err == "" {
				t.Errorf("the seal doesn't say what it could not read: %+v", res.Unread)
			}
			if p := pending(r); len(p) != 1 || p[0] != sub {
				t.Errorf("pending after the failed read: %v, want the entry still there", p)
			}
			r.now = r.now.Add(time.Minute)
			res = r.seal()
			b := r.read()
			if len(b.Entries(0)) != 1 || len(b.Refusals()) != 0 || res.Unread != nil {
				t.Errorf("the next seal: %d entries, refusals %+v, unread %+v; want the entry sealed and nothing refused", len(b.Entries(0)), b.Refusals(), res.Unread)
			}
			if p := pending(r); len(p) != 0 {
				t.Errorf("still pending: %v", p)
			}
		})
	}
}

// An entry the store says it does not hold, or a control record it does
// not hold, is still refused: absent is an answer.
func TestAnAbsentEntryIsStillRefused(t *testing.T) {
	for _, tc := range []struct{ what, reason string }{{"the pending entry", farmbook.ReasonMissing}, {"the control record it cites", farmbook.ReasonRecordGone}} {
		t.Run(tc.what, func(t *testing.T) {
			r, u := unreliableRig(t)
			rec := r.control(r.hud, "grant", "submitgrant:saltmarsh/dana-flow", grantChange("dana", r.now.Add(30*24*time.Hour)), r.now)
			sub := r.book(rec, nil)
			e, _ := farmbook.ControlEntry(rec, r.now)
			if tc.what == "the pending entry" {
				u.absent[sub] = true
			} else {
				u.absent[e.Record] = true
			}
			res := r.seal()
			if res == nil || len(res.Refused) != 1 || res.Refused[0].Reason != tc.reason || res.Unread != nil {
				t.Errorf("absent: result %+v, want refused %s", res, tc.reason)
			}
			if p := pending(r); len(p) != 0 {
				t.Errorf("an absent entry left pending: %v", p)
			}
		})
	}
}

// Entries of one seal depend on one another: a checker admits each
// against what the ones before it made (a record booked once; the
// people's enrolments). So an entry that cannot be read stops the seal
// there: those before it seal, it and every one after it wait in order,
// and none is judged without it.
func TestAnUnreadEntryHoldsBackThoseAfterIt(t *testing.T) {
	r, u := unreliableRig(t)
	var subs []string
	for _, who := range []string{"dana", "noor", "ivo"} {
		rec := r.control(r.hud, "grant", "submitgrant:saltmarsh/"+who+"-flow", grantChange(who, r.now.Add(30*24*time.Hour)), r.now)
		subs = append(subs, r.book(rec, nil))
	}
	u.fail[subs[1]] = 1
	res := r.seal()
	if res == nil || res.Segment == nil || len(res.Refused) != 0 || res.Unread == nil || res.Unread.Submission != subs[1] {
		t.Fatalf("the first seal: %+v", res)
	}
	if n := len(r.read().Entries(0)); n != 1 {
		t.Errorf("the first seal sealed %d entries, want the one before the unread one", n)
	}
	if p := pending(r); len(p) != 2 || p[0] != subs[1] || p[1] != subs[2] {
		t.Errorf("pending %v, want the unread entry and the one after it, in order", p)
	}
	r.now = r.now.Add(time.Minute)
	r.seal()
	b := r.read()
	if len(b.Entries(0)) != 3 || len(b.Refusals()) != 0 {
		t.Errorf("after the next seal: %d entries, refusals %+v", len(b.Entries(0)), b.Refusals())
	}
	for k, s := range b.Entries(0) {
		if s.ID == "" || k > 0 && s.Entry.Position != b.Entries(0)[k-1].Entry.Position+1 {
			t.Errorf("entry %d out of order: %+v", k, s.Entry)
		}
	}
}

// A sealer that starts afresh replays the sealed book into its checkers.
// A read that fails there is no answer either: the seal stops and the
// next one loads again. Before, the sealed entry "counted for nothing",
// so its record was not booked, and a second entry citing the same record
// was sealed as if new.
func TestAFailedReadDuringTheReplayStopsTheSeal(t *testing.T) {
	r, _ := unreliableRig(t)
	rec := r.control(r.hud, "bind", "deploymentbinding:farm", map[string]any{"owner": "noor", "to": "studio/*"}, r.now)
	r.book(rec, nil)
	r.seal()
	e, _ := farmbook.ControlEntry(rec, r.now)

	u := &unreliable{MemoryStore: r.store, fail: map[string]int{e.Record: 1}, absent: map[string]bool{}}
	r.sealer = sealerOver(r, u) // a new leader: it loads the book
	r.now = r.now.Add(time.Minute)
	r.book(rec, nil) // the same record booked again
	res, err := r.sealer.Seal(r.ctx)
	if err == nil && res != nil && len(res.Refused) == 0 {
		t.Fatalf("a record booked twice was sealed again after a failed read in the replay: %+v", res)
	}
	r.now = r.now.Add(time.Minute)
	res, err = r.sealer.Seal(r.ctx)
	if err != nil || res == nil || len(res.Refused) != 1 || res.Refused[0].Reason != farmbook.ReasonBooked {
		t.Errorf("the next seal: %+v %v, want the second booking refused as booked", res, err)
	}
}

// A reader's read that fails comes back as itself, so the HUD answers
// that the service is unavailable; only an object absent, or not what its
// ID says, is the book's fault (ErrBook, which the HUD answers 409).
func TestAReaderSaysAFailedReadIsAFailedRead(t *testing.T) {
	for _, what := range []string{"a segment", "an entry"} {
		t.Run(what, func(t *testing.T) {
			r := newRig(t)
			r.book(r.control(r.hud, "grant", "submitgrant:saltmarsh/dana-flow", grantChange("dana", r.now.Add(30*24*time.Hour)), r.now), nil)
			r.seal()
			id := r.read().Entries(0)[0].ID
			if what == "a segment" {
				st, _ := r.ptr.Read(r.ctx)
				id = st.Head.Segment
			}
			for _, absent := range []bool{false, true} {
				u := &unreliable{MemoryStore: r.store, fail: map[string]int{}, absent: map[string]bool{}}
				if absent {
					u.absent[id] = true
				} else {
					u.fail[id] = 1
				}
				rd := &farmbook.Reader{Farm: r.farm.ID, Roots: r.farm.Roots, Store: u, Pointer: r.ptr}
				_, _, err := rd.Sync(r.ctx)
				switch {
				case absent && !errors.Is(err, farmbook.ErrBook):
					t.Errorf("%s absent: %v, want the book's fault", what, err)
				case !absent && (errors.Is(err, farmbook.ErrBook) || !errors.Is(err, errServer)):
					t.Errorf("%s unreadable once: %v, want the store's error, not the book's fault", what, err)
				}
				if !absent {
					if _, _, err := rd.Sync(r.ctx); err != nil {
						t.Errorf("%s: the next read: %v", what, err)
					}
				}
			}
		})
	}
}
