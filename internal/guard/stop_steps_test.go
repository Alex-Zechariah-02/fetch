// An archiver that is stopped between any two of its steps leaves each file whole:
// the source stays until its receipt is saved, and then it goes.

package guard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// expiring ends after its error was asked for a number of times.
type expiring struct {
	context.Context
	left atomic.Int64
}

func (e *expiring) Err() error {
	if e.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

// idleArchiver is an archiver that the test alone drives, with one rotated file
// named name in the log folder.
func idleArchiver(t *testing.T, name string, budget int64) *archiver {
	t.Helper()
	dir := t.TempDir()
	cfg := logSettings(Storage{MinFree: 1, Reserve: 4096})
	l, err := openLog(t.Context(), filepath.Join(dir, LogFile("orders")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	writeRotation(t, dir, name)
	return newArchiver(l, Storage{Archive: filepath.Join(t.TempDir(), "archive"), ArchiveBytes: budget, MinFree: 1})
}

func TestStoppedArchiverBeginsNothing(t *testing.T) {
	t.Parallel()
	const name = "orders-security.log.1"
	r := idleArchiver(t, name, 0)
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	r.pass(stopped)
	if _, err := os.Stat(r.dir); !os.IsNotExist(err) {
		t.Errorf("the archive folder was made after the stop (%v)", err)
	}
	if _, err := os.Stat(reserveName(r.log.path)); !os.IsNotExist(err) {
		t.Errorf("the reserve was made after the stop (%v)", err)
	}
	if _, err := os.Stat(filepath.Join(r.live, name)); err != nil {
		t.Errorf("the rotated file: %v", err)
	}
}

// A reserve is whole or missing, and a stop before its first byte leaves it missing.
func TestStoppedArchiverLeavesNoPartReserve(t *testing.T) {
	t.Parallel()
	r := idleArchiver(t, "orders-security.log.1", 0)
	reserve := &r.log.reserves.general
	for steps := range 200 {
		ctx := &expiring{Context: t.Context()}
		ctx.left.Store(int64(steps))
		r.keepReserve(ctx)
		if _, err := os.Stat(reserve.path + ".tmp"); !os.IsNotExist(err) {
			t.Errorf("stopped after %d steps: the unfinished reserve stays (%v)", steps, err)
		}
		info, err := os.Stat(reserve.path)
		switch {
		case os.IsNotExist(err):
		case err != nil:
			t.Fatal(err)
		case info.Size() != reserve.size, steps < 2:
			t.Errorf("stopped after %d steps: the reserve holds %d bytes", steps, info.Size())
		}
		if ctx.left.Load() >= 0 {
			return
		}
		if err == nil {
			remove(t, reserve.path)
		}
	}
	t.Error("a reserve takes more than 200 steps")
}

func TestArchiverStopsBetweenAnyTwoSteps(t *testing.T) {
	t.Parallel()
	for kindOf, tc := range map[string]struct {
		packed bool
		budget int64
	}{"plain file": {}, "compressed file": {packed: true}, "evicted file": {budget: 1}} {
		t.Run(kindOf, func(t *testing.T) {
			t.Parallel()
			r := idleArchiver(t, "orders-security.log.1", tc.budget)
			r.pass(t.Context())
			for steps := range 200 {
				name := fmt.Sprintf("orders-security.log.%d", steps+2)
				writeRotation(t, r.live, name)
				source := filepath.Join(r.live, name)
				if tc.packed {
					if _, err := pack(t.Context(), source, r.live, unboundedArchive); err != nil {
						t.Fatal(err)
					}
					remove(t, source)
					source += securitylog.PackedSuffix
				}
				remove(t, r.log.reserves.general.path)
				ctx := &expiring{Context: t.Context()}
				ctx.left.Store(int64(steps))
				r.pass(ctx)
				r.settled(t, steps, source)
				if ctx.left.Load() >= 0 {
					return // The pass ended before the stop.
				}
				r.pass(t.Context())
				r.settled(t, steps, source)
				if _, err := os.Stat(source); !os.IsNotExist(err) {
					t.Errorf("stopped after %d steps: the next pass did not archive the file (%v)", steps, err)
				}
				// A pass looks at each archived file, so one that stays would add a step.
				if tc.budget == 0 {
					remove(t, filepath.Join(r.dir, name+securitylog.PackedSuffix))
				}
			}
			t.Error("a pass takes more than 200 steps")
		})
	}
}

// settled checks the folders after a pass that was stopped after steps steps.
func (r *archiver) settled(t *testing.T, steps int, source string) {
	t.Helper()
	for _, dir := range []string{r.live, r.dir} {
		partial, err := filepath.Glob(filepath.Join(dir, "*.tmp"))
		hidden, hiddenErr := filepath.Glob(filepath.Join(dir, ".*tmp"))
		if err != nil || hiddenErr != nil || len(partial)+len(hidden) > 0 {
			t.Errorf("stopped after %d steps: partial files %v %v (%v %v)", steps, partial, hidden, err, hiddenErr)
		}
	}
	name := strings.TrimSuffix(filepath.Base(source), securitylog.PackedSuffix)
	rs := slices.DeleteFunc(fileRecords(t, r.log.path), func(r record) bool { return r.File != name })
	_, sourceErr := os.Stat(source)
	if receipts := count(rs, kindArchived); receipts > 1 || (receipts == 1) != os.IsNotExist(sourceErr) {
		t.Errorf("stopped after %d steps: %d receipts, the source: %v", steps, receipts, sourceErr)
	}
	copied := filepath.Join(r.dir, name+securitylog.PackedSuffix)
	if _, err := os.Stat(copied); os.IsNotExist(sourceErr) && (count(rs, kindEvicted) == 1) != os.IsNotExist(err) {
		t.Errorf("stopped after %d steps: %d evictions recorded, the copy: %v", steps, count(rs, kindEvicted), err)
	}
	if !r.usable.Load() {
		t.Errorf("stopped after %d steps: the archive is reported unusable", steps)
	}
	if info, err := os.Stat(reserveName(r.log.path)); err == nil && info.Size() != r.log.reserves.general.size {
		t.Errorf("stopped after %d steps: the reserve holds %d bytes, want %d", steps, info.Size(), r.log.reserves.general.size)
	}
}
