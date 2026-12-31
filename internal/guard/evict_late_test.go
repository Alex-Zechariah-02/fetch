// A late eviction: the log recovers between the pick of a file and its record.

package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// A file picked for a refused write stays when the log recovers before the
// writer takes the eviction; a pick over a budget is still evicted then.
func TestRecoveryStopsALateEviction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	// evict belongs to one goroutine
	halt(t, l)
	name := securitylog.RotatedName(l.path, time.Unix(0, 0))
	if err := os.WriteFile(name, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l.spaceFails.Store(1)
	r := &archiver{live: dir, log: l}
	f := securitylog.File{Name: filepath.Base(name), Dir: dir, Bytes: 3}
	l.spaceSettled.Store(1) // the recovery between the pick and its record
	if err := r.evict(t.Context(), f, reasonPressure, 1); err == nil {
		t.Error("a recovered failure still evicted")
	}
	if _, err := os.Stat(name); err != nil {
		t.Fatalf("the picked file: %v", err)
	}
	if err := r.evict(t.Context(), f, "log_budget", 0); err != nil {
		t.Fatalf("an eviction over the budget: %v", err)
	}
	if _, err := os.Stat(name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file over the budget: %v, want it gone", err)
	}
}

// Refused writes before a deletion ends share that one deletion; a refusal
// after the deletion selects one more file so a still-full disk frees itself.
func TestSpaceFailuresShareOneDeletion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
		if err != nil {
			t.Fatal(err)
		}
		defer l.close()
		halt(t, l)
		f1 := securitylog.RotatedName(l.path, time.Unix(100, 0))
		f2 := securitylog.RotatedName(l.path, time.Unix(200, 0))
		for _, p := range []string{f1, f2} {
			if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait() // the writer has read the state that fail changes
		for range 3 {
			if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
				t.Fatal(err)
			}
		}
		r := &archiver{live: dir, log: l}
		files := []securitylog.File{
			{Name: filepath.Base(f1), Dir: dir, Bytes: 3},
			{Name: filepath.Base(f2), Dir: dir, Bytes: 3},
		}
		if got := r.underPressure(files, r.spaceSeen); got != securitylog.Take(0, 1) {
			t.Fatalf("first pick = %+v, want index 0 seen 1", got)
		}
		if err := r.evict(t.Context(), files[0], reasonPressure, 1); err != nil {
			t.Fatalf("first eviction: %v", err)
		}
		if r.spaceSeen != 3 {
			t.Fatalf("spaceSeen after first eviction = %d, want 3", r.spaceSeen)
		}
		if got := r.underPressure(files[1:], r.spaceSeen); got != (securitylog.Choice{}) {
			t.Fatalf("pick before new refusal = %+v, want none", got)
		}
		if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
			t.Fatal(err)
		}
		if got := r.underPressure(files[1:], r.spaceSeen); got != securitylog.Take(0, 4) {
			t.Fatalf("pick after new refusal = %+v, want index 0 seen 4", got)
		}
		if err := r.evict(t.Context(), files[1], reasonPressure, 4); err != nil {
			t.Fatalf("second eviction: %v", err)
		}
		if r.spaceSeen != 4 {
			t.Fatalf("spaceSeen after second eviction = %d, want 4", r.spaceSeen)
		}
	})
}

func TestFailedEvictionSettlesNoSpaceFailures(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	halt(t, l)
	missing := securitylog.RotatedName(l.path, time.Unix(100, 0))
	l.spaceFails.Store(2)
	r := &archiver{live: dir, log: l}
	f := securitylog.File{Name: filepath.Base(missing), Dir: dir, Bytes: 3}
	if err := r.evict(t.Context(), f, reasonPressure, 1); err == nil {
		t.Fatal("evict on missing file succeeded, want error")
	}
	if r.spaceSeen != 0 {
		t.Fatalf("spaceSeen after failed eviction = %d, want 0", r.spaceSeen)
	}
}
