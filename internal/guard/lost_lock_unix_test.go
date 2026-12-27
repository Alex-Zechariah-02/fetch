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
