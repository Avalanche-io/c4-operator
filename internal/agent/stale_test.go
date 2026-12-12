// What a fixed temp name beside a file costs: whatever holds that name (a
// writer killed part way, or another writing the same file at the same
// moment) stops the write, or has its bytes renamed over the file. Each
// writer here takes a temp name of its own; a folder left at the old name
// stands in for whatever holds it.

package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAUnitKeyIsWrittenBesideAStaleTemp(t *testing.T) {
	p := filepath.Join(t.TempDir(), "unit.key")
	os.Mkdir(p+".tmp", 0o755)
	if err := writePrivateFile(p, []byte("k")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	b, _ := os.ReadFile(p)
	if err != nil || fi.Mode().Perm() != 0o600 || string(b) != "k" {
		t.Fatalf("%v %q %v", fi.Mode().Perm(), b, err)
	}
}

func TestASessionIsCopiedBesideAStaleTemp(t *testing.T) {
	dir := t.TempDir()
	src, p := filepath.Join(dir, "src.jsonl"), filepath.Join(dir, "view", "s.jsonl")
	os.WriteFile(src, []byte("{}\n"), 0o644)
	os.MkdirAll(p+".tmp", 0o755)
	if err := copyFile(src, p); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	b, _ := os.ReadFile(p)
	if err != nil || fi.Mode().Perm() != 0o600 || string(b) != "{}\n" {
		t.Fatalf("%v %q %v", fi.Mode().Perm(), b, err)
	}
}
