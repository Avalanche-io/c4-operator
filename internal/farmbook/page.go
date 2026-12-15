package farmbook

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/Avalanche-io/c4-operator/hud/api"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/schema"
)

// Page is the book as GET /api/v1/book/farm?since= serves it
// (internal/hud/API.md): the signed segments after since, the entries they
// seal, and the entries pending the seal. A client checks it with
// CheckPage against the last head it kept.
type Page struct {
	Farm  string `json:"farm"`
	Since int64  `json:"since"`
	// Head is the book's sealed head now.
	Head Head `json:"head"`
	// Segments are the signed segments (book/v1 bundles) sealing positions
	// after Since, oldest first, and always the last one the page reaches,
	// so a client whose head is current still gets it to compare.
	Segments []json.RawMessage `json:"segments"`
	// Entries are the sealed entries after Since, through the last
	// segment's last position.
	Entries []PageEntry `json:"entries"`
	// Pending are the entries waiting for the seal, at provisional
	// positions: what the HUD judges with, and what no verifier counts.
	Pending []PageEntry `json:"pending"`
	// Refused are the entries the page's segments refused, as stored, each
	// under its submission's C4 ID (Segment the segment that refused it),
	// for a reader who may see them: an entry whose author is not proven
	// only to the person it names and the farm's admins. A reader checks
	// each against a submission its segment refuses (CheckPage) and
	// verifies who made it itself; nothing here says who did. An entry
	// the store doesn't hold is not listed: its refusal is in its segment.
	Refused []PageEntry `json:"refused"`
	// More says the page stopped at a segment before the head: read again
	// from Next.
	More bool  `json:"more,omitempty"`
	Next int64 `json:"next"`
}

// PageEntry is one entry as stored. An entry keeps what only its person
// and the farm's admins may read (10.4 item 19: the addresses a device was
// seen at) out of its hashed form, as a private part it names by C4 ID: a
// salted commitment, so the entry's ID says nothing of it. Private is that
// part, for a reader who may read it; for anyone else Redacted says
// "private", and the entry still checks against its ID. An entry a book
// adopted from before private parts, with its addresses in it, is withheld
// whole from anyone else (Entry null, Redacted "entry").
type PageEntry struct {
	ID       string          `json:"id"`
	Position int64           `json:"position"`
	Segment  int64           `json:"segment,omitempty"`
	Entry    json.RawMessage `json:"entry"`
	Private  json.RawMessage `json:"private,omitempty"`
	Redacted []string        `json:"redacted,omitempty"`
	// Act is the person's act the entry's record cites, as the HUD shows
	// it (Reader.Act): served beside the entry, never part of it, so the
	// entry's ID doesn't change for it. None for an entry withheld whole.
	Act *api.Act `json:"act,omitempty"`
	// Binding is the entry's record's signer followed to its deployment
	// binding and owner, by book order (Reader.Signer), with a label where
	// it leads to none: served beside the entry, never part of it.
	Binding *api.SignerBinding `json:"binding,omitempty"`
	// Record is the control record a refused control entry cites, as
	// stored, so a reader can verify who made the act: only on a refused
	// control entry, and only when it verifies as that entry's (never the
	// bytes of whatever an entry not proven names).
	Record json.RawMessage `json:"record,omitempty"`
}

// Redactions a page entry may carry.
const (
	RedactedPrivate = "private"
	RedactedEntry   = "entry"
)

// NewPage is the page of view after since: whole segments, as many as hold
// about limit entries (at least one), then the pending entries.
func NewPage(v *View, since int64, limit int) *Page {
	p := &Page{Farm: v.Farm, Since: since, Head: v.Head(), Segments: []json.RawMessage{}, Entries: []PageEntry{}, Pending: []PageEntry{}, Refused: []PageEntry{}}
	p.Next = max(since, 0)
	n := 0
	for _, s := range v.Segments(since) {
		if n >= limit && len(p.Segments) > 0 {
			p.More = true
			break
		}
		p.Segments = append(p.Segments, json.RawMessage(s.Signed))
		// Its refusals, by ID: the HUD fills in the entries it may serve.
		for _, r := range s.Refused {
			p.Refused = append(p.Refused, PageEntry{ID: r.Submission, Segment: s.Number})
		}
		for k, id := range s.Entries {
			pos := s.First + int64(k)
			if pos <= since {
				continue
			}
			p.Entries = append(p.Entries, PageEntry{ID: id, Position: pos, Segment: s.Number, Entry: v.entries[pos-1].Raw})
			n++
		}
		p.Next = max(p.Next, s.Last)
	}
	if !p.More {
		for _, s := range v.pending {
			p.Pending = append(p.Pending, PageEntry{ID: s.ID, Position: s.Entry.Position, Entry: s.Raw})
		}
	}
	return p
}

// CheckPage checks a page a client read with since set to its last head's
// position, and returns the head to keep next: the page's last segment.
// Every segment verifies, is the queue's and this farm's, and follows the
// last head by number, link and time; every entry is the one its segment
// seals at its position, hashes to its ID and names the entry before it,
// redacted or not; and a private part given is the one its entry names. A
// head older than last, or another segment in its place, is ErrRollback:
// that is what stops a rollback, since an older head the queue signed
// verifies by itself. Nothing a page holds makes it panic.
func CheckPage(farm string, roots *x509.CertPool, last LastHead, p *Page) (LastHead, error) {
	next, _, err := CheckPageRefusals(farm, roots, last, p)
	return next, err
}

// CheckPageRefusals is CheckPage, and also checks the page's refused
// entries: each is a submission a segment of the page refuses, and an
// entry given hashes to it, as a record given hashes to the one the entry
// cites. It returns the refusals of the segments new to the client (not
// the head it had), by submission, so a client says each one once.
func CheckPageRefusals(farm string, roots *x509.CertPool, last LastHead, p *Page) (LastHead, map[string]schema.BookRefusal, error) {
	if p == nil {
		return last, nil, fmt.Errorf("%w: no page", ErrBook)
	}
	if err := last.After(p.Head); err != nil {
		return last, nil, err
	}
	if p.Farm != farm {
		return last, nil, fmt.Errorf("%w: the page is farm %.16s's", ErrBook, p.Farm)
	}
	if p.Since != last.Position {
		return last, nil, fmt.Errorf("read from since=%d, the last head's position, to check the page against it", last.Position)
	}
	var prev *Segment
	lastEntry := last.Entry
	if last.Number > 0 {
		prev = &Segment{ID: last.Segment}
		prev.Number, prev.Last = last.Number, last.Position
	}
	var segs []*Segment
	known := map[string]schema.BookRefusal{}
	adoptedTo := int64(0)
	for k, raw := range p.Segments {
		id := c4id(raw)
		if k == 0 && last.Number > 0 && id == last.Segment {
			// the head the client has, when nothing is new: checked when
			// it was new; its refusals may be given again
			for _, r := range heldRefusals(roots, raw) {
				known[r.Submission] = r
			}
			continue
		}
		s, err := checkSegment(farm, roots, id, raw, prev, lastEntry)
		if err != nil {
			if prev != nil && len(segs) == 0 {
				return last, nil, fmt.Errorf("%w: %v", ErrRollback, err)
			}
			return last, nil, err
		}
		segs = append(segs, s)
		if s.Adopted != nil {
			adoptedTo = s.Last
		}
		prev = s
		if n := len(s.Entries); n > 0 {
			lastEntry = s.Entries[n-1]
		}
	}
	next := last
	if prev != nil {
		next = LastHead{Number: prev.Number, Segment: prev.ID, Position: prev.Last, Entry: lastEntry}
	}
	if !p.More && (next.Number != p.Head.Number || next.Segment != p.Head.Segment) {
		return last, nil, fmt.Errorf("%w: the page ends at segment %d, the head it names is %d", ErrBook, next.Number, p.Head.Number)
	}
	listed := map[int64]string{}
	for _, s := range segs {
		for k, id := range s.Entries {
			listed[s.First+int64(k)] = id
		}
	}
	if int64(len(p.Entries)) != next.Position-last.Position {
		return last, nil, fmt.Errorf("%w: the page holds %d entries, its segments seal %d", ErrBook, len(p.Entries), next.Position-last.Position)
	}
	before := last.Entry
	for k, e := range p.Entries {
		want, ok := listed[e.Position]
		if e.Position != last.Position+int64(k)+1 || !ok || want != e.ID {
			return last, nil, fmt.Errorf("%w: entry %.16s at %d isn't the one its segment seals there", ErrBook, e.ID, e.Position)
		}
		if err := checkPageEntry(farm, e, before, e.Position <= adoptedTo); err != nil {
			return last, nil, err
		}
		before = e.ID
	}
	fresh := map[string]schema.BookRefusal{}
	for _, s := range segs {
		for _, r := range s.Refused {
			fresh[r.Submission], known[r.Submission] = r, r
		}
	}
	for _, e := range p.Refused {
		if _, ok := known[e.ID]; !ok {
			return last, nil, fmt.Errorf("%w: refused entry %.16s is no submission the page's segments refuse", ErrBook, e.ID)
		}
		if len(e.Entry) > 0 && string(e.Entry) != "null" && c4id(e.Entry) != e.ID {
			return last, nil, fmt.Errorf("%w: refused entry %.16s hashes to %.16s", ErrBook, e.ID, c4id(e.Entry))
		}
		if len(e.Record) > 0 {
			var cites struct {
				Record string `json:"record"`
			}
			if json.Unmarshal(e.Entry, &cites) != nil || cites.Record != c4id(e.Record) {
				return last, nil, fmt.Errorf("%w: refused entry %.16s is given a record it doesn't cite", ErrBook, e.ID)
			}
		}
	}
	return next, fresh, nil
}

// checkPageEntry checks one entry of a page: whole unless withheld whole,
// its private part the one it names. Only an adopted entry, which keeps
// its address in the hashed entry, may be withheld whole; a later one is
// given with its private part withheld, so a withheld removal or revoke
// can't hide in force what the book ended.
func checkPageEntry(farm string, e PageEntry, before string, adopted bool) error {
	withheld := slices.Contains(e.Redacted, RedactedEntry)
	if withheld {
		if !adopted {
			return fmt.Errorf("%w: entry %d is withheld whole, and only an adopted entry may be", ErrBook, e.Position)
		}
		if len(e.Entry) > 0 && string(e.Entry) != "null" {
			return fmt.Errorf("%w: entry %d is withheld and given", ErrBook, e.Position)
		}
		return nil
	}
	if _, err := checkEntry(farm, e.ID, e.Entry, e.Position, before, adopted); err != nil {
		return err
	}
	var named struct {
		Private string `json:"private"`
	}
	if err := exactFields(e.Entry, &named); err != nil {
		return fmt.Errorf("%w: entry %d: %v", ErrBook, e.Position, err)
	}
	switch {
	case len(e.Private) == 0:
		return nil
	case named.Private == "" || slices.Contains(e.Redacted, RedactedPrivate):
		return fmt.Errorf("%w: entry %d is given a private part it doesn't name", ErrBook, e.Position)
	case c4id(e.Private) != named.Private:
		return fmt.Errorf("%w: entry %d's private part isn't the one it names", ErrBook, e.Position)
	}
	return nil
}

// heldRefusals are the refusals of a segment a client checked before, read
// again from its signed bytes; nothing if they don't verify.
func heldRefusals(roots *x509.CertPool, signed []byte) []schema.BookRefusal {
	v, err := provenance.VerifyBundle(signed, roots)
	if err != nil || v.PredicateType != provenance.PredicateBook {
		return nil
	}
	st, errs := schema.ParseBookSegment(v.Payload)
	if errs != nil {
		return nil
	}
	return st.Predicate.Refused
}
