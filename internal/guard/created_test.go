// A new active file that was made while its metadata could not be read: the log keeps the
// handle, the only proof that the file at the path is its own.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// unread is an opener whose new files give no metadata, because their handles are closed.
func unread(name string, flag int, perm os.FileMode) (*os.File, error) {
	file, err := os.OpenFile(name, flag, perm)
	if err != nil || flag&os.O_EXCL == 0 {
		return file, err
	}
	return file, file.Close()
}

// again is the next attempt of l without the pause before it.
func again(l *securityLog) bool {
	l.tried = time.Time{}
	return l.ready()
}

func TestUnreadFileIsTakenLater(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fail  func(*securityLog) error
		names bool // a whole file that a rotation closed needs no name
	}{
		"rotation":    {(*securityLog).rotate, false},
		"replacement": {func(*securityLog) error { return errors.New("test: sync failed") }, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := unrun(t)
			if err := l.persist(lineOf("GET").line); err != nil {
				t.Fatal(err)
			}
			l.openFile = unread
			err := tc.fail(l)
			if err == nil {
				t.Fatal("a new file without metadata was taken")
			}
			l.recordFailure(err)
			if again(l) || l.currentHealth() != healthDown || l.created == nil {
				t.Fatalf("state %d while the metadata cannot be read, want %d and the file kept", l.currentHealth(), healthDown)
			}
			made, err := os.OpenFile(l.path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			want, err := made.Stat()
			if err != nil {
				t.Fatal(err)
			}
			l.created, l.openFile = made, os.OpenFile
			if !again(l) || l.created != nil {
				t.Fatalf("state %d once the metadata can be read, want %d", l.currentHealth(), healthWriting)
			}
			if got, err := os.Stat(l.path); err != nil || !os.SameFile(got, want) {
				t.Errorf("the log goes on in another file than the one that it made (%v)", err)
			}
			before := rotatedName(t, l)
			if got := fileRecords(t, l.path); len(got) != 1 || got[0].Kind != kindRecovered || (got[0].File == before) != tc.names {
				t.Errorf("the new file holds %+v after %s, want the record of the recovery, which names it: %t", got, before, tc.names)
			}
		})
	}
}

// Another program can take the path meanwhile: its file stays, and the log goes on once
// that file is gone.
func TestUnreadFileYieldsToAForeignOne(t *testing.T) {
	t.Parallel()
	l := unrun(t)
	if err := l.persist(lineOf("GET").line); err != nil {
		t.Fatal(err)
	}
	l.openFile = unread
	l.recordFailure(errors.New("test: sync failed"))
	again(l)
	away, err := os.Create(filepath.Join(filepath.Dir(l.path), "away"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(l.path), os.WriteFile(l.path, []byte(foreignContent), 0o600)); err != nil {
		t.Fatal(err)
	}
	l.created, l.openFile = away, os.OpenFile
	for range 2 {
		taken := again(l)
		if got, err := os.ReadFile(l.path); err != nil || string(got) != foreignContent || taken {
			t.Fatalf("state %d and %q at the path (%v), want the other program's file and a log that waits", l.currentHealth(), got, err)
		}
	}
	if err := os.Remove(l.path); err != nil {
		t.Fatal(err)
	}
	if !again(l) {
		t.Errorf("state %d with the path free again, want %d", l.currentHealth(), healthWriting)
	}
}

func TestStopClosesAnUnreadFile(t *testing.T) {
	t.Parallel()
	cfg := small(Storage{})
	cfg.openFile = unread
	l := openTest(t, filepath.Join(t.TempDir(), LogFile("orders")), cfg, true)
	for range 20 {
		l.note(&record{Kind: kindHandled})
	}
	l.close()
	// The handle is closed already, so closing it once more tells that the stop did it.
	if err := l.result(); !errors.Is(err, os.ErrClosed) {
		t.Errorf("the stop: %v, want %v", err, os.ErrClosed)
	}
}
