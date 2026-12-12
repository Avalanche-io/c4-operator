// What a fixed temp name beside a file costs: whatever holds that name (a
// writer killed part way, or another writing the same file at the same
// moment) stops the write, or has its bytes renamed over the file. Each
// writer here takes a temp name of its own; a folder left at the old name
// stands in for whatever holds it.

package main

import (
	"bytes"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestAUnitFileIsWrittenBesideAStaleTemp(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".c4", "progress")
	os.MkdirAll(p+".tmp", 0o755)
	if err := writeAtomic(p, []byte("0.5\n")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	b, _ := os.ReadFile(p)
	if err != nil || fi.Mode().Perm() != 0o644 || string(b) != "0.5\n" {
		t.Fatalf("%v %q %v", fi.Mode().Perm(), b, err)
	}
}

func TestAPreviewIsWrittenBesideAStaleTemp(t *testing.T) {
	dir := t.TempDir()
	src, p := filepath.Join(dir, "f.png"), filepath.Join(dir, "f.preview.png")
	var b bytes.Buffer
	png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 4)))
	os.WriteFile(src, b.Bytes(), 0o644)
	os.Mkdir(p+".tmp", 0o755)
	if err := previewNative(src, p, 2); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("%v %v", fi, err)
	}
	f, _ := os.Open(p)
	defer f.Close()
	if img, err := png.Decode(f); err != nil || img.Bounds().Dx() != 2 {
		t.Fatalf("the preview: %v", err)
	}
}
