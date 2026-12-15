package farmbook_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/farmbook"
	"github.com/Avalanche-io/c4-operator/internal/provenance/provtest"
)

// rejecting refuses every device entry as rejected, as the people's
// issuer's checker did on a read that failed, before a failed read refused
// nothing.
type rejecting struct{}

func (rejecting) Kinds() []string { return []string{"device"} }
func (rejecting) Admit(context.Context, []byte, farmbook.Placement) ([]byte, time.Time, error) {
	return nil, time.Time{}, farmbook.Refuse(farmbook.ReasonRejected, errors.New("its record: 503"))
}

// A refusal signed as missing or record-missing while the store holds the
// object today was wrongful (a read that failed, before a failed read
// refused nothing): CheckRefusals lists it, with the entry, so an operator
// can ask its author to act again. One whose object is still absent was
// rightful. A rejected refusal can't be told from a rightful one by its
// reason, so it is counted as not judged, never as none.
func TestCheckRefusalsFindsTheWrongfulOnes(t *testing.T) {
	r, u := unreliableRig(t)
	r.sealer = sealerOver(r, u)
	r.sealer.Checkers = func() []farmbook.Checker {
		return []farmbook.Checker{&farmbook.ControlChecker{Farm: r.farm.ID, Roots: r.farm.Roots, Store: u}, rejecting{}}
	}
	grant := func(who string) []byte {
		return r.control(r.hud, "grant", "submitgrant:saltmarsh/"+who+"-flow", grantChange(who, r.now.Add(time.Hour)), r.now)
	}
	// Refused as missing, the entry absent then, held now.
	wrongMissing := r.book(grant("dana"), nil)
	u.absent[wrongMissing] = true
	// Refused as record-missing, the record absent then, held now.
	recNoor := grant("noor")
	e, _ := farmbook.ControlEntry(recNoor, r.now)
	wrongRecord := r.book(recNoor, nil)
	u.absent[e.Record] = true
	// Refused as missing, and still absent: rightful.
	rightMissing := r.book(grant("ivo"), nil)
	u.absent[rightMissing] = true
	// Refused as record-missing, the record never stored: rightful.
	rightRecord := r.book(grant("ana"), func(e *farmbook.Entry) { e.Record = provtest.ID("a record no one stored") })
	// A device entry refused as rejected: not judged.
	rejected, err := r.writer.Append(r.ctx, farmbook.Submission{Entry: map[string]any{"kind": "device", "person": "dana", "order": "pending", "at": r.now.Format(time.RFC3339Nano)}})
	if err != nil {
		t.Fatal(err)
	}
	res := r.seal()
	if len(res.Refused) != 5 {
		t.Fatalf("refused %+v, want five", res.Refused)
	}
	delete(u.absent, wrongMissing) // the store answers for them again
	delete(u.absent, e.Record)

	b, _, err := (&farmbook.Reader{Farm: r.farm.ID, Roots: r.farm.Roots, Store: u, Pointer: r.ptr}).Sync(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := farmbook.CheckRefusals(r.ctx, b, u)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, w := range rep.Wrongful {
		got[w.Submission] = w.Reason
		if len(w.Entry) == 0 {
			t.Errorf("wrongful %.16s comes without its entry", w.Submission)
		}
	}
	if len(got) != 2 || got[wrongMissing] != farmbook.ReasonMissing || got[wrongRecord] != farmbook.ReasonRecordGone {
		t.Errorf("wrongful %v, want the two whose objects the store holds now", got)
	}
	if rep.Rightful != 2 || rep.Unjudged != 1 {
		t.Errorf("rightful %d, not judged %d; want 2 (%.16s, %.16s) and 1 (%.16s)", rep.Rightful, rep.Unjudged, rightMissing, rightRecord, rejected[0])
	}

	// A read that fails while checking is no answer: the check stops.
	u.fail[wrongMissing] = 1
	if _, err := farmbook.CheckRefusals(r.ctx, b, u); !errors.Is(err, farmbook.ErrUnread) {
		t.Errorf("a failed read while checking: %v, want it said as unread", err)
	}
}
