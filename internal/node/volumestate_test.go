package node

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A volume's record is durable before it is reported saved: its bytes are
// synced before the rename, and the rename itself by a sync of the
// directory. A save whose directory sync fails is an error, and what it
// leaves under the record's name is the whole record or nothing, never a
// file that won't read (a first record on a node that lost power before
// the data was written was left empty under its name, and every unpublish
// after failed on it). No temporary file is left behind either way.
func TestAVolumeRecordIsDurableOrAnError(t *testing.T) {
	d := &Daemon{Cfg: Config{Root: t.TempDir()}}
	vol := &Volume{ID: "vol-1", Target: "/var/lib/kubelet/pods/p/volumes/v", Project: "show", Capture: true}
	if err := d.saveVolume(vol); err != nil {
		t.Fatal(err)
	}
	if v, err := d.loadVolume("vol-1"); err != nil || v.Target != vol.Target || !v.Capture {
		t.Fatalf("the record: %+v, %v", v, err)
	}

	failed := errors.New("the disk refused the sync")
	d.syncDir = func(string) error { return failed }
	vol2 := &Volume{ID: "vol-2", Target: "/t2", Project: "show"}
	if err := d.saveVolume(vol2); !errors.Is(err, failed) {
		t.Fatalf("a save whose directory sync failed: %v", err)
	}
	if v, err := d.loadVolume("vol-2"); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("it left a record that won't read: %v", err)
	} else if err == nil && v.Target != "/t2" {
		t.Fatalf("it left a different record: %+v", v)
	}
	ents, _ := os.ReadDir(filepath.Dir(d.volumePath("vol-1")))
	for _, e := range ents {
		if filepath.Ext(e.Name()) != ".json" {
			t.Errorf("left behind: %s", e.Name())
		}
	}
}

// Publish records the volume before it mounts it, so an unpublish after a
// crash between the two finds it: a record that can't be saved fails the
// publish, and the mount is never made.
func TestAVolumeIsRecordedBeforeItIsMounted(t *testing.T) {
	d := &Daemon{Cfg: Config{Root: t.TempDir()}}
	var mounted []string
	d.mount = func(target string, lowers []string, upper, work string) error {
		if _, err := d.loadVolume("vol-1"); err != nil {
			t.Errorf("mounted before the record read back: %v", err)
		}
		mounted = append(mounted, target)
		return nil
	}
	failed := errors.New("the disk refused the sync")
	d.syncDir = func(string) error { return failed }
	vol := &Volume{ID: "vol-1", Target: "/t", Project: "show"}
	if err := d.recordAndMount(vol, []string{"/l1"}, "/u", "/w"); !errors.Is(err, failed) || len(mounted) != 0 {
		t.Fatalf("a record that couldn't be saved: %v, mounted %v", err, mounted)
	}
	d.syncDir = nil
	if err := d.recordAndMount(vol, []string{"/l1"}, "/u", "/w"); err != nil || len(mounted) != 1 {
		t.Fatalf("a record saved: %v, mounted %v", err, mounted)
	}
}
