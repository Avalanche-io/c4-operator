package view

import (
	"errors"
	"io"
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

type failingReader struct{ r io.Reader }

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, errors.New("input/output error")
	}
	return n, err
}

// A read that fails part way, after some bytes, is an error too, never
// the C4 ID of the bytes before it or the zero ID.
func TestAReadFailingPartWayHasNoID(t *testing.T) {
	id, err := Identify(&failingReader{r: strings.NewReader("first half")})
	if err == nil || !id.IsNil() {
		t.Fatalf("a read failing after 10 bytes: %s, %v", id, err)
	}
	if id, err := Identify(strings.NewReader("all of it")); err != nil || id != c4.Identify(strings.NewReader("all of it")) {
		t.Fatalf("a whole read: %s, %v", id, err)
	}
}

// ScanDir of a tree holding a file that can't be read fails, naming it,
// rather than giving a view with a hole or a zero ID in it.
func TestScanDirRefusesWhatCannotBeRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads a file whatever its mode")
	}
	root := t.TempDir()
	p := filepath.Join(root, "frame.exr")
	if err := os.WriteFile(p, []byte("bytes"), 0o000); err != nil {
		t.Fatal(err)
	}
	if v, err := ScanDir(root); err == nil || !strings.Contains(err.Error(), "frame.exr") {
		t.Fatalf("a tree with an unreadable file: %v, %v", v, err)
	}
}

// A view holding a regular file with no C4 ID (what a capture recorded
// before 2026-11-09 when HashFile gave the zero ID for a file it could not
// read: the c4m encoder writes the zero ID as "-") is refused when it is
// resolved, naming the file. That refusal is how such a stored view is
// found: it does not materialize.
func TestAViewWithANullIDFileIsRefusedAtResolve(t *testing.T) {
	freshTries(t)
	root := NewNode("")
	root.Dir("shots/").Files["frame.exr"] = FileEntry("frame.exr", 64, c4.ID{}, false)
	root.Files["ok.txt"] = FileEntry("ok.txt", 2, c4.Identify(strings.NewReader("ok")), false)
	v := FromNode(root)
	recs, err := v.Records()
	if err != nil {
		t.Fatalf("the records of a view with a null-ID file: %v", err)
	}
	st := objStore{}
	for _, r := range recs {
		st[r.ID] = r.Data
	}
	all, _ := NewFilter(nil)
	r, err := FromID(v.ID, st, all)
	if !errors.Is(err, ErrIncomplete) || !strings.Contains(err.Error(), "shots/frame.exr has no content ID") {
		t.Fatalf("resolving a view with a null-ID file: %v, %v", r, err)
	}
}
