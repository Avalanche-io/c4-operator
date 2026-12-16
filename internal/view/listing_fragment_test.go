package view

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
	"github.com/Avalanche-io/c4/c4m"
	"github.com/Avalanche-io/c4/store"
)

// fragmentCase stores a view holding a.txt and a changeset over it adding
// x.txt: a patch over a base, which opens with a bare C4 ID. It returns
// the store and the changeset's byte ID.
func fragmentCase(t *testing.T) (*store.RAM, c4.ID) {
	t.Helper()
	ram := store.NewRAM()
	n := NewNode("")
	n.Files = map[string]*c4m.Entry{"a.txt": FileEntry("a.txt", 1, c4.Identify(strings.NewReader("a")), false)}
	base := FromNode(n)
	publish(t, ram, base)
	applied, err := Apply(context.Background(), base.ID, []Edit{{Path: "x.txt", Entry: FileEntry("", 1, c4.Identify(strings.NewReader("x")), false)}}, StoreRecords(ram))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range applied.Records {
		putBytes(t, ram, r.ID, r.Data)
	}
	id := c4.Identify(bytes.NewReader(applied.Changeset))
	putBytes(t, ram, id, applied.Changeset)
	return ram, id
}

// A folder's C4 ID names its one-level listing. A description whose folder
// line, carried by reference, names a patch over a base is not resolved:
// read as the folder's listing, the patch's entries would be mounted as
// the folder's contents and its base never built (a c4m with a base is a
// fragment, never a whole tree). The refusal names the folder and the ID,
// at the top level and below it, by bytes and by stored ID.
func TestAFolderNamingAPatchOverABaseIsNotResolved(t *testing.T) {
	ram, frag := fragmentCase(t)
	top := c4m.NewManifest()
	top.AddEntry(&c4m.Entry{Name: "a.txt", Size: 1, C4ID: c4.Identify(strings.NewReader("a")), Timestamp: c4m.NullTimestamp()})
	top.AddEntry(&c4m.Entry{Name: "sub/", Size: -1, C4ID: frag, Timestamp: c4m.NullTimestamp()})
	deep := c4m.NewManifest()
	deep.AddEntry(&c4m.Entry{Name: "d/", Size: -1, Timestamp: c4m.NullTimestamp()})
	deep.AddEntry(&c4m.Entry{Name: "sub/", Depth: 1, Size: -1, C4ID: frag, Timestamp: c4m.NullTimestamp()})
	for _, c := range []struct {
		name, folder string
		m            *c4m.Manifest
	}{{"top level", "sub/", top}, {"one level down", "d/sub/", deep}} {
		desc, err := c4m.Marshal(c.m)
		if err != nil {
			t.Fatal(err)
		}
		descID := c4.Identify(bytes.NewReader(desc))
		putBytes(t, ram, descID, desc)
		for _, read := range []struct {
			how string
			fn  func() (*Resolved, error)
		}{
			{"by bytes", func() (*Resolved, error) { return FromBytes(desc, ram, Filter{}) }},
			{"by ID", func() (*Resolved, error) { return FromID(descID, ram, Filter{}) }},
		} {
			r, err := read.fn()
			if err == nil {
				var paths []string
				for _, f := range r.View().Files {
					paths = append(paths, f.Path)
				}
				t.Fatalf("%s, %s: resolved, holding %v", c.name, read.how, paths)
			}
			for _, want := range []string{c.folder, frag.String(), "a patch over a base, not a listing"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("%s, %s: the refusal does not say %q: %v", c.name, read.how, want, err)
				}
			}
		}
	}
}

// The record reader and the resolver read a fetched object as a listing
// through one function, so they refuse a patch over a base alike.
func TestTheTwoListingReadersAgree(t *testing.T) {
	ram, frag := fragmentCase(t)
	data, err := ReadObject(ram, frag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRecord(data); !errors.Is(err, ErrNotAListing) {
		t.Fatalf("the record reader: %v", err)
	}
	m := c4m.NewManifest()
	m.AddEntry(&c4m.Entry{Name: "sub/", Size: -1, C4ID: frag, Timestamp: c4m.NullTimestamp()})
	desc, _ := c4m.Marshal(m)
	if _, err := FromBytes(desc, ram, Filter{}); !errors.Is(err, ErrNotAListing) {
		t.Fatalf("the resolver: %v", err)
	}
}
