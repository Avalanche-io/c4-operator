package durable

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A file is written whole with the mode its caller says: 0600 as core's
// writer leaves it, or a wider one set before the directory sync. A
// directory sync that fails is the write's error, and nothing is left
// beside the file.
func TestAFileEndsWithTheModeAsked(t *testing.T) {
	dir := t.TempDir()
	for _, mode := range []os.FileMode{0o600, 0o644} {
		p := filepath.Join(dir, mode.String())
		if err := WriteFile(p, []byte("data"), mode, nil); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(p)
		if b, _ := os.ReadFile(p); err != nil || fi.Mode().Perm() != mode || string(b) != "data" {
			t.Fatalf("mode %v: %v, %q, %v", mode, fi.Mode().Perm(), b, err)
		}
	}
	failed := errors.New("the disk refused the sync")
	if err := WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600, func(string) error { return failed }); !errors.Is(err, failed) {
		t.Fatalf("a failed directory sync: %v", err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 3 {
		t.Fatalf("left in the folder: %v", ents)
	}
}
