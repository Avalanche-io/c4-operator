package view

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Avalanche-io/c4"
)

// A file whose read fails has no C4 ID: HashFile returns the error. Before,
// it returned the zero ID (what c4.Identify gives on a failed read, with
// no error of its own), the file's size and no error, so a capture or a
// scan recorded the file under the zero ID as if that were its content.
// The failing file here is a directory, which opens and stats as a file
// and then fails to read.
func TestHashFileReturnsAFailedRead(t *testing.T) {
	dir := t.TempDir()
	id, _, err := HashFile(dir)
	if err == nil {
		t.Fatalf("a file whose read fails: id %s (zero %v), no error", id, id.IsNil())
	}
	// an ordinary file still hashes to its C4 ID
	p := filepath.Join(t.TempDir(), "frame.exr")
	if err := os.WriteFile(p, []byte("bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, size, err := HashFile(p)
	if err != nil || size != 5 || got != c4.Identify(strings.NewReader("bytes")) {
		t.Fatalf("an ordinary file: %s %d %v", got, size, err)
	}
}
