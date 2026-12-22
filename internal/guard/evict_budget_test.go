// Eviction decisions enforce exhausted live capacity without disabling its bound.

package guard

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestEvictionHonorsRemainingBytes(t *testing.T) {
	t.Parallel()
	files := []securitylog.File{{Name: "oldest", Dir: "live", Bytes: 1}}
	for _, scenario := range []struct {
		remaining int64
		want      int
	}{
		{-1, 0},
		{0, 0},
		{1, -1},
	} {
		if got := securitylog.OldestOver(files, false, scenario.remaining); got != scenario.want {
			t.Errorf("remaining %d: selected %d, want %d", scenario.remaining, got, scenario.want)
		}
	}
}

func TestArchiveBudgetRetainsItsDisabledMode(t *testing.T) {
	t.Parallel()
	files := []securitylog.File{{Name: "oldest", Dir: "archive", Bytes: 2, Archived: true}}
	for _, scenario := range []struct {
		budget int64
		want   securitylog.Choice
	}{
		{0, securitylog.Choice{}},
		{1, securitylog.Take(0, 0)},
		{2, securitylog.Choice{}},
	} {
		r := archiver{dir: "archive", budget: scenario.budget}
		if got := r.overArchive(files, 0, 0); got != scenario.want {
			t.Errorf("archive budget %d: selected %+v, want %+v", scenario.budget, got, scenario.want)
		}
	}
}

// A space failure that the log recovered from evicts nothing when an
// unrelated failure takes the log down later.
func TestRecoveredSpaceFailureEvictsNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := newLog(filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.file.Close() })
	if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) || l.currentHealth() != healthNoSpace {
		t.Fatalf("a full disk gave %v and health %v", err, l.currentHealth())
	}
	l.tried = time.Time{}
	if !l.ready() {
		t.Fatal("the log did not resume")
	}
	if err := l.fail(errors.New("sync refused")); !errors.Is(err, errLogFailed) || l.currentHealth() != healthDown {
		t.Fatalf("a failed sync gave %v and health %v", err, l.currentHealth())
	}
	r := &archiver{live: dir, log: l}
	files := []securitylog.File{{Name: "oldest", Dir: dir, Bytes: 1}}
	if got := r.underPressure(files, 0); got != (securitylog.Choice{}) {
		t.Fatalf("a settled space failure picked %+v, want nothing", got)
	}
}
