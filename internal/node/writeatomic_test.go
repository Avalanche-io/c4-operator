// What a fixed temp name beside a file costs: whatever holds that name (a
// writer killed part way, or another writing the same file at the same
// moment) stops the write, or has its bytes renamed over the file. Each
// writer here takes a temp name of its own; a folder left at the old name
// stands in for whatever holds it.

package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAControlFileIsWrittenBesideAStaleTemp(t *testing.T) {
	p := filepath.Join(t.TempDir(), "steer")
	os.Mkdir(p+".tmp", 0o755)
	if err := writeFileAtomic(p, "x"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	b, _ := os.ReadFile(p)
	if err != nil || fi.Mode().Perm() != 0o644 || string(b) != `"x"` {
		t.Fatalf("%v %q %v", fi.Mode().Perm(), b, err)
	}
}
