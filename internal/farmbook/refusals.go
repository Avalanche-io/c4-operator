package farmbook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Wrongful is a refusal the book signed that the store contradicts today:
// refused as missing while the store holds the entry, or as record-missing
// while it holds the record the entry cites. Before a read that failed
// refused nothing, one failed read could sign either.
type Wrongful struct {
	Submission string
	Reason     string
	Segment    int64
	// Entry is the refused entry as stored; Record, for a record-missing
	// refusal, the record it cites.
	Entry, Record []byte
}

// RefusalReport is what CheckRefusals found. Rightful counts refusals as
// missing or record-missing whose object is still absent. Unjudged counts
// refusals as rejected (the people's issuer's checker gave that for a read
// that failed, and for an entry it rightly refused), and record-missing
// ones whose entry is gone: neither can be judged from what is stored, so
// a report with no wrongful refusals is "none found", never "none".
type RefusalReport struct {
	Wrongful           []Wrongful
	Rightful, Unjudged int
}

// CheckRefusals reads the store for the object behind each refusal in b
// that a failed read could have caused. A read that fails is no answer:
// the check stops, marked Unread, and is run again.
func CheckRefusals(ctx context.Context, b *Book, st Store) (*RefusalReport, error) {
	rep := &RefusalReport{}
	get := func(id string) ([]byte, bool, error) {
		raw, err := st.Get(ctx, id)
		switch {
		case err == nil:
			return raw, true, nil
		case errors.Is(err, ErrNotFound):
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("%.16s: %w", id, Unread(err))
	}
	for _, s := range b.segments {
		for _, r := range s.Refused {
			switch r.Reason {
			case ReasonMissing:
				raw, held, err := get(r.Submission)
				if err != nil {
					return nil, err
				}
				if !held || c4id(raw) != r.Submission {
					rep.Rightful++
					continue
				}
				rep.Wrongful = append(rep.Wrongful, Wrongful{Submission: r.Submission, Reason: r.Reason, Segment: s.Number, Entry: raw})
			case ReasonRecordGone:
				raw, held, err := get(r.Submission)
				if err != nil {
					return nil, err
				}
				if !held {
					rep.Unjudged++
					continue
				}
				var e struct {
					Record string `json:"record"`
				}
				if json.Unmarshal(raw, &e) != nil || !IsC4ID(e.Record) {
					rep.Rightful++ // it cited no record by C4 ID
					continue
				}
				rec, held, err := get(e.Record)
				if err != nil {
					return nil, err
				}
				if !held || c4id(rec) != e.Record {
					rep.Rightful++
					continue
				}
				rep.Wrongful = append(rep.Wrongful, Wrongful{Submission: r.Submission, Reason: r.Reason, Segment: s.Number, Entry: raw, Record: rec})
			case ReasonRejected:
				rep.Unjudged++
			}
		}
	}
	return rep, nil
}
