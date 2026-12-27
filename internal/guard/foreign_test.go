// A file that the log did not open at its active path is never deleted, renamed
// or written, whatever the recovery tried before.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

const foreignContent = "foreign-content-must-stay\n"

func TestRetryKeepsForeignActive(t *testing.T) {
	t.Parallel()
	for name, fresh := range map[string]bool{"after an empty file": true, "after a file with records": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), LogFile("orders"))
			l, err := openLog(t.Context(), path, logSettings(Storage{}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(l.close)
			if err := l.commit(t.Context(), &record{Kind: kindHandled}); err != nil {
				t.Fatal(err)
			}
			l.fresh = fresh
			refused := errors.New("no file handle left")
			l.openFile = func(name string, _ int, perm os.FileMode) (*os.File, error) {
				return nil, errors.Join(refused, os.WriteFile(name, []byte(foreignContent), perm))
			}
			if err := l.reopen(); !errors.Is(err, refused) {
				t.Fatalf("first attempt = %v, want the open's error", err)
			}
			l.openFile = os.OpenFile
			if err := l.reopen(); err == nil {
				t.Error("the retry took a path that holds a foreign file")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != foreignContent {
				t.Fatalf("foreign file after the retry = %q, %v", got, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := l.reopen(); err != nil {
				t.Fatalf("attempt with the path free again: %v", err)
			}
		})
	}
}

func TestRotationKeepsForeignActive(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), LogFile("orders"))
	l, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	if err := l.commit(t.Context(), &record{Kind: kindHandled}); err != nil {
		t.Fatal(err)
	}
	l.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if err := os.WriteFile(name, []byte(foreignContent), perm); err != nil {
			return nil, err
		}
		return os.OpenFile(name, flag, perm)
	}
	if err := l.rotate(); err == nil {
		t.Error("the rotation went on in a file that it did not create")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != foreignContent {
		t.Fatalf("foreign file after the rotation = %q, %v", got, err)
	}
	l.openFile = os.OpenFile
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := l.reopen(); err != nil {
		t.Fatalf("attempt with the path free again: %v", err)
	}
}

// The rotation after a write moves the full file aside and meets another program's
// file at the free path: the log stops until that file is gone.
func TestWriteAfterRotationKeepsForeignActive(t *testing.T) {
	t.Parallel()
	const foreign = "a line of another program without its end"
	var armed atomic.Bool
	cfg := small(Storage{})
	cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if armed.CompareAndSwap(true, false) {
			if err := os.WriteFile(name, []byte(foreign), perm); err != nil {
				return nil, err
			}
		}
		return os.OpenFile(name, flag, perm)
	}
	path := filepath.Join(t.TempDir(), LogFile("orders"))
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	armed.Store(true)
	for n := 0; armed.Load(); n++ {
		// The write that fills the file is saved before the rotation fails.
		if err := admit(l, "GET"); n > 20 || err != nil && armed.Load() {
			t.Fatalf("no rotation after %d records: %v", n, err)
		}
	}
	if err := admit(l, "GET"); err == nil {
		t.Error("a request was admitted while the log has no file of its own")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != foreign {
		t.Fatalf("the other program's file = %q, %v", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the log to go on in a new file", func() bool { return admit(l, "GET") == nil })
}

// A rotation that cannot move the file aside goes on only in the log's own file.
func TestFailedRotationKeepsForeignActive(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l, err := openLog(t.Context(), filepath.Join(dir, LogFile("orders")), small(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	if err := admit(l, "GET"); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(other)
	if err != nil {
		t.Fatal(err)
	}
	// Windows keeps an open file at its path, so the log's note of its file changes instead.
	l.activeInfo = info
	saved := 1
	for ; admit(l, "GET") == nil; saved++ {
		if saved > 20 {
			t.Fatal("the log goes on in a file that is not its own")
		}
	}
	// The refused one is the record after which the rotation failed.
	if n := count(fileRecords(t, l.path), kindAdmitted); n != saved+1 {
		t.Errorf("%d records in the file, want the %d from before the rotation", n, saved+1)
	}
	if err := os.Remove(l.path); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the log to go on in a new file", func() bool { return admit(l, "GET") == nil })
}
