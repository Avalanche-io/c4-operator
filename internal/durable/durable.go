// Package durable writes a file whole and durably: core's durable writer
// (a temp file of its own beside the target, synced, then renamed over
// it), then a sync of the directory, which makes the rename itself
// durable. After a power loss the target is the old file or the new one,
// whole, never one cut short under its name. ReplaceUnsynced is the one
// exception, and its name says so: whole but not synced, for files a
// writer rewrites often and a reader polls, which a power cut may lose at
// no cost.
package durable

import (
	"os"
	"path/filepath"

	"github.com/Avalanche-io/c4/store"
)

// WriteFile puts data at path, ending with the given mode. Core's writer
// makes the file 0600; a wider mode is set after the rename and before the
// directory sync, so between the two the file is 0600, never wider than
// asked. Each caller says its file's mode, so a durability change can't
// change one by accident. syncDir syncs the directory after the rename;
// nil is store.SyncDir (tests put a failing one in its place).
func WriteFile(path string, data []byte, mode os.FileMode, syncDir func(dir string) error) error {
	w, err := store.NewDurableWriter(path)
	if err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		w.Abort()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	if mode != 0o600 {
		if err := os.Chmod(path, mode); err != nil {
			return err
		}
	}
	if syncDir == nil {
		syncDir = store.SyncDir
	}
	return syncDir(filepath.Dir(path))
}

// ReplaceUnsynced puts data at path whole, without syncing: written to a temp file
// of its own beside path, given mode, then renamed over it. A reader sees
// the old file or the new one, never part of one, and the new one has its
// mode from the moment it has the name. The mode is set as given, not
// narrowed by the umask. It is for files a writer rewrites often and a
// reader polls (a unit's progress, a pod's control files), which a power
// cut may lose at no cost; a record that must survive one is WriteFile's.
// On an error the file at path is as it was, and no temp is left.
func ReplaceUnsynced(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return err
}
