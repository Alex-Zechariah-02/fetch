//go:build !windows

// The folder or the lock file of a running log goes away and comes back. Windows moves
// neither while the log has them open.

package guard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// swapped puts an empty folder in the place of dir. The result puts dir back, and fails
// the test when the log left something in the other folder.
func swapped(t *testing.T, dir string) (back func()) {
	t.Helper()
	if err := errors.Join(os.Rename(dir, dir+".old"), os.Mkdir(dir, 0o700)); err != nil {
		t.Error(err)
	}
	return func() {
		t.Helper()
		if err := errors.Join(os.Remove(dir), os.Rename(dir+".old", dir)); err != nil {
			t.Error(err)
		}
	}
}

// unlocked moves the lock file of the log at path away. The result puts it back.
func unlocked(t *testing.T, path string) (back func()) {
	t.Helper()
	if err := os.Rename(path+".lock", path+".away"); err != nil {
		t.Error(err)
	}
	return func() {
		t.Helper()
		if err := os.Rename(path+".away", path+".lock"); err != nil {
			t.Error(err)
		}
	}
}

func logFolder(t *testing.T) (dir, path string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "log")
	makeFolder(t, dir)
	return dir, filepath.Join(dir, LogFile("orders"))
}

func TestLostFolderKeepsItsRecords(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(t *testing.T, dir, path string) func(){
		"folder": func(t *testing.T, dir, _ string) func() { return swapped(t, dir) },
		"lock":   func(t *testing.T, _, path string) func() { return unlocked(t, path) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dir, path := logFolder(t)
				l := openTest(t, path, logSettings(Storage{}), true)
				defer l.close()
				if err := admit(l, "GET"); err != nil {
					t.Fatal(err)
				}
				// Between two looks of the writer's timer.
				synctest.Sleep(300 * time.Millisecond)
				back := lose(t, dir, path)
				if err := admit(l, "PUT"); !errors.Is(err, errLogTaken) {
					t.Errorf("the admission that the writer holds: %v, want %v", err, errLogTaken)
				}
				if err := admit(l, "POST"); !errors.Is(err, errLogFailed) || errors.Is(err, errLogTimeout) {
					t.Errorf("an admission without the folder: %v, want a refusal at once", err)
				}
				l.note(&record{Kind: kindHandled, Method: "DELETE"})
				synctest.Sleep(retryEvery / 2)
				back()
				synctest.Sleep(retryEvery/2 - 1)
				if !l.unavailable() {
					t.Error("the log went on between two attempts")
				}
				synctest.Sleep(1)
				if l.unavailable() {
					t.Errorf("state %d after the next attempt, want a log that writes", l.currentHealth())
				}
				if err := admit(l, "PATCH"); err != nil {
					t.Error(err)
				}
				l.close()
				if err := l.result(); err != nil {
					t.Error(err)
				}
				if got, want := methodsOf(records(t, dir)), []string{"GET", "PUT", "DELETE", "PATCH"}; !slices.Equal(got, want) {
					t.Errorf("the log holds %v, want %v", got, want)
				}
			})
		})
	}
}

// The lock goes after the rename of a rotation: the log has no file to go on in.
func TestIdentityLostInARotation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir, path := logFolder(t)
		var back func()
		cfg := small(Storage{})
		cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
			if flag&os.O_EXCL == 0 || back != nil {
				return os.OpenFile(name, flag, perm)
			}
			back = unlocked(t, path)
			return nil, errors.New("test: open failed")
		}
		l := openTest(t, path, cfg, true)
		defer l.close()
		saved := 1
		for ; admit(l, "GET") == nil; saved++ {
			if saved > 20 {
				t.Fatal("the log does not rotate")
			}
		}
		l.note(&record{Kind: kindHandled})
		synctest.Sleep(3 * retryEvery)
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) || l.currentHealth() != healthLost {
			t.Errorf("state %d and a file at the path (%v), want neither a change nor a file without the lock", l.currentHealth(), err)
		}
		back()
		synctest.Sleep(retryEvery)
		if got, want := kindsOf(fileRecords(t, path)), []kind{kindRecovered, kindHandled}; !slices.Equal(got, want) {
			t.Errorf("the replacement holds %v, want %v", got, want)
		}
		l.close()
		if err := l.result(); err != nil {
			t.Error(err)
		}
		if n := count(records(t, dir), kindAdmitted); n != saved {
			t.Errorf("%d admissions saved, want %d", n, saved)
		}
	})
}

func TestSavedBatchIsNotRepeated(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir, path := logFolder(t)
		var back func()
		cfg := small(Storage{})
		cfg.syncFile = func(file *os.File) error {
			err := syncActive(file)
			if end, endErr := logicalEnd(file); err == nil && endErr == nil && end >= cfg.limit && back == nil {
				back = swapped(t, dir)
			}
			return err
		}
		l := openTest(t, path, cfg, true)
		defer l.close()
		saved := 1
		var err error
		for ; err == nil; saved++ {
			if saved > 20 {
				t.Fatal("the log does not rotate")
			}
			err = admit(l, "GET")
		}
		if !errors.Is(err, errLogSaved) || l.currentHealth() != healthLost {
			t.Errorf("state %d and %v for the batch that was saved, want %v", l.currentHealth(), err, errLogSaved)
		}
		synctest.Sleep(retryEvery)
		back()
		synctest.Sleep(retryEvery)
		if err := admit(l, "PUT"); err != nil {
			t.Error(err)
		}
		if got := fileRecords(t, filepath.Join(dir, rotatedName(t, l))); len(got) != saved {
			t.Errorf("the rotated file holds %d records, want %d with the last one once", len(got), saved)
		}
		l.close()
		if err := l.result(); err != nil {
			t.Error(err)
		}
	})
}

// The lock goes while a later attempt opens the file: the log waits for it as it does
// after the opening, and touches no file meanwhile.
func TestIdentityLostInTheOpening(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		_, path := logFolder(t)
		var opens atomic.Int32
		var back func()
		cfg := logSettings(Storage{})
		cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
			switch opens.Add(1) {
			case 1:
				return nil, errors.New("test: open failed")
			case 2:
				back = unlocked(t, path)
			}
			return os.OpenFile(name, flag, perm)
		}
		l := openTest(t, path, cfg, false)
		defer l.close()
		l.note(&record{Kind: kindHandled})
		synctest.Sleep(4 * retryEvery)
		if n, state := opens.Load(), l.currentHealth(); n != 2 || state != healthLost {
			t.Errorf("state %d after %d opens, want %d after 2", state, n, healthLost)
		}
		back()
		synctest.Sleep(retryEvery)
		if err := l.openError(); l.unavailable() || err != nil {
			t.Errorf("the log is not open with its lock: %v", err)
		}
		l.close()
		if got, want := kindsOf(fileRecords(t, path)), []kind{kindHandled}; !slices.Equal(got, want) {
			t.Errorf("the log holds %v, want %v", got, want)
		}
	})
}

// changing runs change at the first read of a file.
type changing struct {
	context.Context
	change func()
}

func (c *changing) Err() error {
	if c.change != nil {
		c.change()
		c.change = nil
	}
	return c.Context.Err()
}

// The log of a later version refuses the start for good, but not in a folder that took the
// place of the log's own while the opening read it.
func TestForeignSchemaRefusesNothing(t *testing.T) {
	t.Parallel()
	dir := planted(t, map[string]string{"log/" + LogFile("orders"): torn, "log/" + newerFile: unversioned, "other/" + newerFile: versioned})
	own, other := filepath.Join(dir, "log"), filepath.Join(dir, "other")
	cfg := logSettings(Storage{})
	l := newLog(filepath.Join(own, LogFile("orders")), cfg)
	l.health.Store(int32(healthOpening))
	defer func() {
		if err := errors.Join(l.file.Close(), l.releaseOwner()); err != nil {
			t.Error(err)
		}
	}()
	err := l.begin(&changing{t.Context(), func() {
		if err := errors.Join(os.Rename(own, own+".old"), os.Rename(other, own)); err != nil {
			t.Error(err)
		}
	}}, cfg)
	if !errors.Is(err, errIdentity) || final(err) {
		t.Errorf("an opening that read another folder: %v, want %v", err, errIdentity)
	}
	if err := errors.Join(os.Rename(own, other), os.Rename(own+".old", own)); err != nil {
		t.Fatal(err)
	}
	if err := l.begin(t.Context(), cfg); err != nil {
		t.Fatalf("the opening with the log's own folder back: %v", err)
	}
}

// The test whether a folder takes a write leaves a trace, so another folder gets none.
func TestLostFolderIsNotProbed(t *testing.T) {
	t.Parallel()
	dir, path := logFolder(t)
	l := openTest(t, path, logSettings(Storage{Archive: filepath.Join(t.TempDir(), "archive")}), true)
	defer l.close()
	back := swapped(t, dir)
	defer back()
	before := time.Unix(1, 0)
	if err := os.Chtimes(dir, before, before); err != nil {
		t.Fatal(err)
	}
	if err := l.archive.fault(t.Context(), securitylog.File{Dir: dir, Name: "one.log"}, errors.New("a step failed")); !errors.Is(err, errIdentity) {
		t.Errorf("the pass goes on in another folder: %v", err)
	}
	if info, err := os.Stat(dir); err != nil || !info.ModTime().Equal(before) {
		t.Errorf("the other folder was written to: %v", err)
	}
}
