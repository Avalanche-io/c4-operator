package farmcli

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/keystore"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/provenance/people"
)

// sealedOwnerIssuer is newBookedOwnerIssuer with what a farm with a farm
// book has besides: the HUD's page of the book (GET /api/v1/book/farm, the
// entries sealed and those pending the seal) and the queue's sealer, which
// the test runs instead of a clock.

// atOnce is how long "at once" may take: a call that does not wait for
// the seal returns well within it, on a loaded machine too, while one that
// waited would take ownerSealWait, set to 30 s or more where atOnce is
// asked (60 s by default). (At 1 s, a loaded full suite could fail it.)
const atOnce = 10 * time.Second

func sealedOwnerIssuer(t *testing.T) (*ownerIssuer, func()) {
	t.Helper()
	o, seal, _ := bookedFarm(t, false)
	return o, seal
}

// bookedFarm is sealedOwnerIssuer with two of a real farm's states: a
// sealer that refuses every people's entry (refusePeople: the seal can
// refuse what was pending), and, while busy is set, one more entry on the
// page's pending list (a busy farm's control entries and renewals, or a
// HUD that says something waits when nothing does: the client never
// checks the pending list, only waits on it).
func bookedFarm(t *testing.T, refusePeople bool) (*ownerIssuer, func(), *atomic.Bool) {
	t.Helper()
	o := newBookedOwnerIssuer(t)
	book := o.index.Book
	queue, err := provenance.NewSigner(context.Background(), func(_ context.Context, pub ed25519.PublicKey) ([]*x509.Certificate, error) {
		c, err := o.scratch.CA.Issue(pub, provenance.ComponentIdentity("queue"), 48*time.Hour, time.Now())
		return []*x509.Certificate{c, o.scratch.CA.Cert}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	sealer := &farmbook.Sealer{Farm: book.Farm, Roots: book.Roots, Store: book.Store, Pointer: book.Pointer, Own: book.Own, Signer: queue, Log: logr.Discard(),
		Checkers: func() []farmbook.Checker {
			cs := []farmbook.Checker{&farmbook.ControlChecker{Farm: book.Farm, Roots: book.Roots, Store: book.Store}}
			if !refusePeople {
				cs = append(cs, people.NewBookChecker(book.Farm, book.Roots, book.Store))
			}
			return cs
		}}
	busy := &atomic.Bool{}
	o.mux.HandleFunc("GET /api/v1/book/farm", func(w http.ResponseWriter, r *http.Request) {
		since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		v, err := book.View(r.Context(), time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		p := farmbook.NewPage(v, since, 100)
		if busy.Load() && !p.More {
			p.Pending = append(p.Pending, farmbook.PageEntry{ID: "c4pending", Position: p.Head.Position + 1})
		}
		json.NewEncoder(w).Encode(p)
	})
	seal := func() {
		t.Helper()
		if _, err := sealer.Seal(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return o, seal, busy
}

// up checks the owner it has just enrolled against the farm's own record
// of it, and on a farm with a farm book that record is sealed seconds
// after the enrolment: up waits for the seal, while entries wait for it,
// and then passes. Before, it read the book at once, found no owner
// sealed, and failed with "its index books none" on every fresh farm (2
// of 2 on a farm made that day, 3 of 3 on a scratch farm), passing only
// when run again.
func TestUpWaitsForTheBookToSealItsOwner(t *testing.T) {
	o, seal := sealedOwnerIssuer(t)
	ctx := context.Background()
	st := keystore.Store{Dir: filepath.Join(t.TempDir(), "keys"), FileOnly: true}
	type result struct {
		out *people.OwnerCertified
		err error
	}
	pending := func() int {
		t.Helper()
		v, err := o.index.Book.View(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return len(farmbook.NewPage(v, 0, 100).Pending)
	}
	before := pending()
	done := make(chan result, 1)
	go func() {
		out, err := UpKeys(ctx, o.client, st, "noor", "", false)
		done <- result{out, err}
	}()
	// The book is sealed once the owner's enrolment waits for its seal,
	// as a farm's book seals what waits. Sealed at a fixed second, a slow
	// enrolment (the keystore's durable writes on a busy disk) landed
	// after the only seal, and nothing ever sealed it.
	waiting := time.Now().Add(30 * time.Second)
	for pending() <= before {
		select {
		case r := <-done:
			t.Fatalf("up finished before its owner's enrolment waited for the seal: %v", r.err)
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(waiting) {
			t.Fatal("up enrolled no owner within 30 s")
		}
	}
	select {
	case r := <-done:
		t.Fatalf("up finished before the book sealed its owner: %v", r.err)
	case <-time.After(300 * time.Millisecond):
	}
	seal()
	select {
	case r := <-done:
		if r.err != nil || r.out == nil || r.out.Owner == nil {
			t.Fatalf("up, once the book sealed its owner: %v %+v", r.err, r.out)
		}
		// up again, pinned, on the sealed book: at once
		start := time.Now()
		if _, err := UpKeys(ctx, o.client, st, "noor", r.out.Owner.Device, false); err != nil || time.Since(start) > atOnce {
			t.Fatalf("up again: %v, after %s", err, time.Since(start))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("up still waits after the book sealed its owner")
	}
}

// The wait is only for entries waiting for the seal. A farm whose book
// seals another owner is refused at once, and one that seals nothing in
// time is refused saying so, not as a farm with no owner.
func TestUpRefusesWhatTheBookSealsAndWhatItNeverSeals(t *testing.T) {
	ctx := context.Background()

	o, seal := sealedOwnerIssuer(t)
	st := keystore.Store{Dir: filepath.Join(t.TempDir(), "keys"), FileOnly: true}
	out, err := EnrolOwner(ctx, o.client, st, "noor")
	if err != nil {
		t.Fatal(err)
	}
	seal()
	last := "x"
	if strings.HasSuffix(out.Owner.Device, "x") {
		last = "y"
	}
	other := out.Owner.Device[:len(out.Owner.Device)-1] + last
	start := time.Now()
	if _, err := UpKeys(ctx, o.client, st, "noor", other, false); !errors.Is(err, ErrOwnerKey) || time.Since(start) > atOnce {
		t.Errorf("another owner key than the pinned one, sealed: %v, after %s", err, time.Since(start))
	}

	old := ownerSealWait
	t.Cleanup(func() { ownerSealWait = old })
	ownerSealWait = 600 * time.Millisecond
	o2, _ := sealedOwnerIssuer(t)
	st2 := keystore.Store{Dir: filepath.Join(t.TempDir(), "keys"), FileOnly: true}
	start = time.Now()
	_, err = UpKeys(ctx, o2.client, st2, "noor", "", false)
	if !errors.Is(err, ErrOwnerKey) || !strings.Contains(err.Error(), "sealed no owner within") || time.Since(start) < ownerSealWait {
		t.Errorf("a book that never seals: %v, after %s", err, time.Since(start))
	}
}

// A device record that does not load is an error, never a farm that books
// no owner: "its index books none" once named a read that failed.
func TestTheOwnerCheckReportsARecordItCannotRead(t *testing.T) {
	ctx := context.Background()
	o, seal := sealedOwnerIssuer(t)
	st := keystore.Store{Dir: filepath.Join(t.TempDir(), "keys"), FileOnly: true}
	out, err := EnrolOwner(ctx, o.client, st, "noor")
	if err != nil {
		t.Fatal(err)
	}
	seal()
	o.mux.HandleFunc("/issuer/v1/people/records/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "the store is not answering", http.StatusBadGateway)
	})
	err = UpKeysCheck(ctx, o, st, out.Owner.Device)
	if err == nil || strings.Contains(err.Error(), "books none") || !strings.Contains(err.Error(), "not answering") {
		t.Errorf("a record that does not load: %v", err)
	}
}

// UpKeysCheck is up's owner check alone, on o's farm.
func UpKeysCheck(ctx context.Context, o *ownerIssuer, st keystore.Store, pinned string) error {
	cfg, err := PeopleConfig(ctx, o.client)
	if err != nil {
		return err
	}
	return CheckOwner(ctx, o.client, st, cfg, pinned)
}

// The wait is only while no owner is booked and something waits for the
// seal. A farm whose book has sealed its owner answers at once, pinned
// right or wrong, however much it holds pending (on a busy farm something
// almost always is); one whose seal refused the owner's entry, with
// nothing pending, is refused at once as booking none; and one whose HUD
// says forever that something waits is refused at ownerSealWait, never
// accepted.
func TestTheOwnerCheckWaitsOnlyForASealToCome(t *testing.T) {
	ctx := context.Background()
	old := ownerSealWait
	t.Cleanup(func() { ownerSealWait = old })
	ownerSealWait = 30 * time.Second

	o, seal, busy := bookedFarm(t, false)
	st := keystore.Store{Dir: filepath.Join(t.TempDir(), "keys"), FileOnly: true}
	out, err := EnrolOwner(ctx, o.client, st, "noor")
	if err != nil {
		t.Fatal(err)
	}
	seal()
	busy.Store(true)
	start := time.Now()
	if err := UpKeysCheck(ctx, o, st, out.Owner.Device); err != nil || time.Since(start) > atOnce {
		t.Errorf("its owner sealed, entries pending, the right key: %v, after %s", err, time.Since(start))
	}
	other := out.Owner.Device[:len(out.Owner.Device)-1] + "z"
	if strings.HasSuffix(out.Owner.Device, "z") {
		other = out.Owner.Device[:len(out.Owner.Device)-1] + "y"
	}
	start = time.Now()
	if err := UpKeysCheck(ctx, o, st, other); !errors.Is(err, ErrOwnerKey) || time.Since(start) > atOnce {
		t.Errorf("its owner sealed, entries pending, another key: %v, after %s", err, time.Since(start))
	}

	o, seal, busy = bookedFarm(t, true)
	st = keystore.Store{Dir: filepath.Join(t.TempDir(), "keys"), FileOnly: true}
	if out, err = EnrolOwner(ctx, o.client, st, "noor"); err != nil {
		t.Fatal(err)
	}
	seal() // refuses the owner's entry: nothing sealed, nothing pending
	start = time.Now()
	if err := UpKeysCheck(ctx, o, st, out.Owner.Device); !errors.Is(err, ErrOwnerKey) || !strings.Contains(err.Error(), "books none") || time.Since(start) > atOnce {
		t.Errorf("no owner sealed and nothing pending: %v, after %s", err, time.Since(start))
	}
	busy.Store(true)
	ownerSealWait = 700 * time.Millisecond
	start = time.Now()
	err = UpKeysCheck(ctx, o, st, out.Owner.Device)
	if el := time.Since(start); !errors.Is(err, ErrOwnerKey) || !strings.Contains(err.Error(), "sealed no owner within") || el < ownerSealWait || el > ownerSealWait+atOnce {
		t.Errorf("a HUD that always has something pending, and no owner sealed: %v, after %s", err, el)
	}
	// a caller's deadline ends the wait, said as the owner check's
	ownerSealWait = 30 * time.Second
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := UpKeysCheck(short, o, st, out.Owner.Device); !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "the farm's owner key") {
		t.Errorf("the wait, past the caller's deadline: %v", err)
	}
}
