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

// ReplaceUnsynced leaves the file whole with the mode asked, wider than the umask
// allows os.WriteFile; a rename that fails leaves the target as it was and
// no temp beside it.
func TestReplaceUnsyncedSetsTheModeAndLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "progress")
	if err := ReplaceUnsynced(p, []byte("0.5\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if b, _ := os.ReadFile(p); err != nil || fi.Mode().Perm() != 0o666 || string(b) != "0.5\n" {
		t.Fatalf("%v %q %v", fi.Mode().Perm(), b, err)
	}
	held := filepath.Join(dir, "held")
	os.MkdirAll(filepath.Join(held, "x"), 0o755)
	if err := ReplaceUnsynced(held, []byte("y"), 0o644); err == nil {
		t.Fatal("a rename over a folder succeeded")
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 2 {
		t.Fatalf("left in the folder: %v", ents)
	}
}
