//go:build !windows

// A process that lost the lock of its log leaves the file as its next owner has it.

package guard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Windows refuses to delete a held lock file, so only other systems get here.
func TestStopAfterLostLockLeavesTheFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), LogFile("orders"))
	open := func() *securityLog {
		l, err := openLog(t.Context(), path, logSettings(Storage{}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.close)
		return l
	}
	first := open()
	if err := first.commit(t.Context(), &record{Kind: kindHandled}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path + ".lock"); err != nil {
		t.Fatal(err)
	}
	second := open()
	for range 5 {
		if err := second.commit(t.Context(), &record{Kind: kindHandled}); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	first.close()
	if err := first.result(); !errors.Is(err, ErrIncomplete) {
		t.Errorf("the stop without the lock: %v", err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, saved) {
		t.Errorf("the stop left %d of %d bytes of the next owner's file: %v", len(after), len(saved), err)
	}
}

// Another folder takes the place of the log's own between a save and the rotation
// after it: the log leaves nothing there.
func TestRotationLeavesAnotherFolderEmpty(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "log")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := small(Storage{})
	swapped := false
	cfg.syncFile = func(file *os.File) error {
		info, err := file.Stat()
		if err != nil || info.Size() == 0 || swapped {
			return errors.Join(err, syncActive(file))
		}
		if end, err := logicalEnd(file); err == nil && end >= cfg.limit {
			swapped = true
			return errors.Join(syncActive(file), os.Rename(dir, dir+".old"), os.Mkdir(dir, 0o700))
		}
		return syncActive(file)
	}
	l, err := openLog(t.Context(), filepath.Join(dir, LogFile("orders")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	for n := 0; admit(l, "GET") == nil; n++ {
		if n > 20 {
			t.Fatal("the log goes on without its folder")
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("the other folder holds %v: %v", entries, err)
	}
}
