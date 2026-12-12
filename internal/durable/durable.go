// Package durable writes a file whole and durably: core's durable writer
// (a temp file of its own beside the target, synced, then renamed over
// it), then a sync of the directory, which makes the rename itself
// durable. After a power loss the target is the old file or the new one,
// whole, never one cut short under its name.
package durable

import (
	"path/filepath"

	"github.com/Avalanche-io/c4/store"
)

// WriteFile puts data at path. syncDir syncs the directory after the
// rename; nil is store.SyncDir (tests put a failing one in its place).
// The file's mode is 0600.
func WriteFile(path string, data []byte, syncDir func(dir string) error) error {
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
	if syncDir == nil {
		syncDir = store.SyncDir
	}
	return syncDir(filepath.Dir(path))
}
