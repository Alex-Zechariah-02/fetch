// A late eviction: the log recovers between the pick of a file and its record.

package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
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
	if !l.archive.halt(haltWait) {
		t.Fatal(errArchiverBusy)
	}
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

// Two refused writes evict two files, one for each, as the gateway does.
func TestEachSpaceFailureSelectsOneFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := &securityLog{path: filepath.Join(dir, "orders-security.log"), limit: 1 << 20}
	for range 2 {
		if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
			t.Fatal(err)
		}
	}
	r := &archiver{live: dir, log: l}
	files := []securitylog.File{{Name: "oldest", Dir: dir, Bytes: 1}, {Name: "older", Dir: dir, Bytes: 1}}
	for seen := range l.spaceFails.Load() {
		if got := r.underPressure(files, seen); got != securitylog.Take(0, seen+1) {
			t.Errorf("after %d evictions: picked %+v, want one more", seen, got)
		}
	}
	if got := r.underPressure(files, l.spaceFails.Load()); got != (securitylog.Choice{}) {
		t.Errorf("after an eviction for each failure: picked %+v", got)
	}
}
