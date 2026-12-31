// What changes while the log works on a file: its lock is lost, another write is
// refused, or its new file has a second name.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// midway opens a log with one rotated file and no archiver of its own. Once a
// function is stored in the result, the log calls it after each save.
func midway(t *testing.T) (*archiver, securitylog.File, *atomic.Pointer[func()]) {
	t.Helper()
	dir := t.TempDir()
	saved := new(atomic.Pointer[func()])
	cfg := logSettings(Storage{})
	cfg.syncFile = func(file *os.File) error {
		err := syncActive(file)
		if then := saved.Load(); then != nil {
			(*then)()
		}
		return err
	}
	l, err := openLog(t.Context(), filepath.Join(dir, LogFile("orders")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	halt(t, l)
	name := securitylog.RotatedName(l.path, time.Unix(100, 0))
	if err := os.WriteFile(name, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &archiver{live: dir, log: l}, securitylog.File{Name: filepath.Base(name), Dir: dir, Bytes: 3}, saved
}

func TestLostLockEndsAnEvictionBeforeItsDeletion(t *testing.T) {
	t.Parallel()
	r, f, saved := midway(t)
	lose := func() {
		if err := r.log.owner.Close(); err != nil {
			t.Error(err)
		}
	}
	saved.Store(&lose)
	if err := r.evict(t.Context(), f, "log_budget", 0); err == nil {
		t.Error("the eviction succeeded without the lock")
	}
	if _, err := os.Stat(f.Path()); err != nil {
		t.Errorf("the file, which the next owner has now: %v", err)
	}
}

func TestRefusalDuringAnEvictionSharesIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, f, saved := midway(t)
		synctest.Wait() // the writer has read the state that fail changes
		if err := r.log.fail(fullDisk()); !errors.Is(err, errLogFailed) {
			t.Fatal(err)
		}
		refuse := func() { r.log.spaceFails.Add(1) }
		saved.Store(&refuse)
		if err := r.evict(t.Context(), f, reasonPressure, 1); err != nil {
			t.Fatal(err)
		}
		saved.Store(nil)
		rest := []securitylog.File{{Name: "orders-security-later.log", Dir: f.Dir, Bytes: 3}}
		if got := r.underPressure(rest, r.spaceSeen); got != (securitylog.Choice{}) {
			t.Errorf("pick after the deletion = %+v, want none", got)
		}
	})
}

func TestLostLockKeepsTheReserves(t *testing.T) {
	t.Parallel()
	l, _ := archived(t, logSettings(Storage{Reserve: 4 << 20}))
	t.Cleanup(l.close)
	reserves := []string{l.reserves.general.path, l.reserves.evict.path}
	waitUntil(t, "both reserves", func() bool {
		for _, path := range reserves {
			if _, err := os.Stat(path); err != nil {
				return false
			}
		}
		return true
	})
	halt(t, l)
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	if l.releaseReserve() || l.releaseEvictReserve() {
		t.Error("a reserve was released without the lock")
	}
	for _, path := range reserves {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the reserve, which the next owner has now: %v", err)
		}
	}
}

func TestReopenRefusesAFileWithTwoNames(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), LogFile("orders"))
	l, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	l.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		file, err := os.OpenFile(name, flag, perm)
		if err != nil {
			return nil, err
		}
		return file, os.Link(name, name+".second")
	}
	if err := l.reopen(); !errors.Is(err, securitylog.ErrUnsafe) {
		t.Errorf("reopen = %v, want %v", err, securitylog.ErrUnsafe)
	}
}

// The stop of a log that cannot save says so, and not that it ran out of time.
func TestStopNamesTheFailedFlush(t *testing.T) {
	t.Parallel()
	var broken atomic.Bool
	cfg := logSettings(Storage{})
	cfg.syncFile = func(file *os.File) error {
		if broken.Load() {
			return errors.New("test: sync failed")
		}
		return syncActive(file)
	}
	cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if broken.Load() {
			return nil, errors.New("test: open failed")
		}
		return os.OpenFile(name, flag, perm)
	}
	l, err := openLog(t.Context(), filepath.Join(t.TempDir(), LogFile("orders")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	broken.Store(true)
	l.note(&record{Kind: kindHandled})
	l.close()
	var end *stopError
	if err := l.result(); !errors.As(err, &end) || !end.ended || end.late || !errors.Is(err, errLogFailed) {
		t.Errorf("the stop: %v, want the failed flush as its cause", err)
	}
}
