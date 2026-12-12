package objcache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
)

// commitBytes caches data under id whatever it hashes to, as a fill taken
// on its source's word, or rot, leaves it.
func commitBytes(t *testing.T, c *Cache, id c4.ID, data string) {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), "tmp")
	if err := os.WriteFile(tmp, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Commit(tmp, id); err != nil {
		t.Fatal(err)
	}
}

// Refused takes out each copy, the plain one and the executable variant,
// only if its bytes are not id's.
func TestRefusedTakesOutOnlyWrongCopies(t *testing.T) {
	s, err := OpenSet(t.TempDir(), Options{Mode: 0o666, ExecMode: 0o777, Budget: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.Partition("p")
	id := c4.Identify(strings.NewReader("right"))

	// The wrong copy, and an executable variant made from it.
	commitBytes(t, c, id, "wrong")
	if _, err := c.ExecPath(id); err != nil {
		t.Fatal(err)
	}
	removed, err := c.Refused(id)
	if err != nil || !removed {
		t.Fatalf("the refused copy: removed %v, %v", removed, err)
	}
	if c.Has(id) {
		t.Fatal("the refused copy is still cached")
	}
	if _, err := os.Stat(c.ExecPathOf(id)); err == nil {
		t.Fatal("the executable variant made from it is still there")
	}

	// A right copy committed after the wrong one was sent stays when the
	// refusal of the wrong one comes late.
	commitBytes(t, c, id, "wrong")
	if err := c.Remove(id); err != nil {
		t.Fatal(err)
	}
	commitBytes(t, c, id, "right")
	if removed, err := c.Refused(id); err != nil || removed {
		t.Fatalf("a late refusal: removed %v, %v", removed, err)
	}
	if b, _ := c.ReadAll(id); string(b) != "right" {
		t.Fatalf("cached now: %q", b)
	}

	// A right executable variant stays when the plain copy is refused.
	if _, err := c.ExecPath(id); err != nil {
		t.Fatal(err)
	}
	if err := c.Remove(id); err != nil {
		t.Fatal(err)
	}
	commitBytes(t, c, id, "wrong")
	if _, err := c.Refused(id); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(c.ExecPathOf(id)); err != nil || string(b) != "right" {
		t.Fatalf("the right executable variant: %q, %v", b, err)
	}
}

// What decides is the copy's bytes, never which file it is. A file's
// identity (device and inode) is no record of what it holds: a removed
// file's inode number can be given to the next file made (Linux reuses
// them; APFS does not), so a right copy committed after a wrong one was
// sent looked like the file that was sent, and was taken out. Refused now
// takes no file identity at all: the right copy stays because its bytes
// are id's. On main this test passed the right copy's own FileInfo as the
// file sent, which is what inode reuse produces, and the copy was removed.
func TestARightCopyStaysWhateverItsInode(t *testing.T) {
	s, err := OpenSet(t.TempDir(), Options{Mode: 0o666, ExecMode: 0o777, Budget: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.Partition("p")
	id := c4.Identify(strings.NewReader("right"))
	commitBytes(t, c, id, "right")
	if removed, err := c.Refused(id); err != nil || removed {
		t.Fatalf("a right copy, refused late: removed %v, %v", removed, err)
	}
	if b, _ := c.ReadAll(id); string(b) != "right" {
		t.Fatalf("cached now: %q", b)
	}
	// and a wrong copy goes, whatever was sent
	if err := c.Remove(id); err != nil {
		t.Fatal(err)
	}
	commitBytes(t, c, id, "wrong")
	if removed, err := c.Refused(id); err != nil || !removed || c.Has(id) {
		t.Fatalf("a wrong copy: removed %v, %v, still cached %v", removed, err, c.Has(id))
	}
}

// A copy that can't be read is an error and stays: its bytes are unknown,
// so they are not known to be wrong. (Before, c4.Identify's zero ID for a
// failed read was a mismatch, and the copy went as "not id's".) The copy
// here is a directory, which opens and then fails to read.
func TestACopyThatCannotBeReadStays(t *testing.T) {
	s, err := OpenSet(t.TempDir(), Options{Mode: 0o666, ExecMode: 0o777, Budget: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := s.Partition("p")
	id := c4.Identify(strings.NewReader("right"))
	if err := os.MkdirAll(c.Path(id), 0o755); err != nil {
		t.Fatal(err)
	}
	removed, err := c.Refused(id)
	if err == nil || removed {
		t.Fatalf("a copy that can't be read: removed %v, %v", removed, err)
	}
	if _, err := os.Stat(c.Path(id)); err != nil {
		t.Fatalf("it went: %v", err)
	}
}
