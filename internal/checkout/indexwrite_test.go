package checkout

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// The refreshed git index is written whole and durably: what reads back is
// what was written, with git's mode 0644, nothing is left beside it, and a directory sync that
// fails is the write's error (a power loss could otherwise leave the index
// short, and git would refuse the checkout until someone removed it). Run
// on a plain folder: no mount is needed.
func TestTheIndexIsWrittenDurably(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ".git")
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "index")
	if err := writeDurable(p, []byte("DIRC index")); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "DIRC index" {
		t.Fatalf("the index: %q, %v", b, err)
	}
	// git writes its index 0644, and a checkout is read under other uids
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("the index's mode: %v, %v; want 0644", fi.Mode().Perm(), err)
	}
	was := syncDir
	t.Cleanup(func() { syncDir = was })
	failed := errors.New("the disk refused the sync")
	syncDir = func(string) error { return failed }
	if err := writeDurable(p, []byte("DIRC again")); !errors.Is(err, failed) {
		t.Fatalf("a write whose rename could not be made durable: %v", err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("left beside the index: %v", ents)
	}
}
