// A file that the log did not open at its active path is never deleted, renamed
// or written, whatever the recovery tried before.

package guard

import (
	"errors"
	"os"
	"path/filepath"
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
