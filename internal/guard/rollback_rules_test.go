// Failure-rule precedence for active-file writes: failed truncate, failed
// zero-fill sync, failed batch sync, and non-space write errors always enter
// replacement and leave the general reserve intact.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// A failed truncate during rollback never calls sync, never releases the
// reserve, and enters replacement.
func TestRollbackFailedTruncateReplacesFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fill     bool
		truncErr error
	}{
		{name: "after zero fill space failure", fill: true, truncErr: syscall.EIO},
		{name: "after record write space failure", fill: false, truncErr: syscall.EIO},
		{name: "truncate disk full", fill: false, truncErr: fullDisk()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l, dir := rollbackLog(t)
			seedSize := l.size
			l.filled = seedSize
			line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/fail-trunc"})
			ff := &faultFile{
				File: l.file,
				onWrite: func(_ []byte, _ int64) (int, error, bool) {
					return 0, &os.PathError{Op: "write", Err: fullDisk()}, true
				},
				onTruncate: func(int64) error {
					return tc.truncErr
				},
			}
			err := l.saveTo(ff, line, tc.fill)
			if err == nil || spaceError(err) {
				t.Fatalf("saveTo after failed truncate = %v, want non-space error", err)
			}
			if slices.Contains(ff.ops, "sync") {
				t.Fatalf("sync ran after failed truncate: %v", ff.ops)
			}
			if _, statErr := os.Stat(l.reserves.general.path); statErr != nil {
				t.Fatalf("general reserve released despite failed truncate: %v", statErr)
			}
			if failErr := l.fail(err); !errors.Is(failErr, errLogFailed) {
				t.Fatalf("fail response = %v, want %v", failErr, errLogFailed)
			}
			if got := l.currentHealth(); got != healthDown {
				t.Fatalf("health after failed truncate = %d, want healthDown (%d)", got, healthDown)
			}
			retryNow(l)
			if !l.ready() {
				t.Fatal("log did not replace file after failed truncate")
			}
			go l.run()
			l.close()
			got := recovered(t, dir)
			if got.Reason != "sync_failed" || got.Offset != seedSize {
				t.Fatalf("recovery record = %+v, want sync_failed at offset %d", got, seedSize)
			}
		})
	}
}

// Failed zero-fill sync, non-space write errors and prefilled-tail recovery
// follow the failure-rule order.
func TestFailureRulesOrder(t *testing.T) {
	t.Parallel()
	t.Run("zero fill sync failure enters replacement", func(t *testing.T) {
		t.Parallel()
		l, _ := rollbackLog(t)
		l.filled = l.size
		line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/fill-sync"})
		syncs := 0
		ff := &faultFile{
			File: l.file,
			onSync: func() error {
				syncs++
				if syncs == 1 {
					return fullDisk()
				}
				return nil
			},
		}
		err := l.saveTo(ff, line, true)
		if err == nil || spaceError(err) {
			t.Fatalf("zero fill sync failure = %v, want non-space error", err)
		}
		if slices.Contains(ff.ops, "truncate") || slices.Contains(ff.ops, "write") {
			t.Fatalf("zero fill sync failure rolled back or wrote record: %v", ff.ops)
		}
		if _, statErr := os.Stat(l.reserves.general.path); statErr != nil {
			t.Fatalf("general reserve released after zero fill sync failure: %v", statErr)
		}
		if failErr := l.fail(err); !errors.Is(failErr, errLogFailed) {
			t.Fatalf("fail response = %v, want %v", failErr, errLogFailed)
		}
		if got := l.currentHealth(); got != healthDown {
			t.Fatalf("health = %d, want healthDown (%d)", got, healthDown)
		}
	})

	t.Run("non-space write error enters replacement", func(t *testing.T) {
		t.Parallel()
		for _, fill := range []bool{true, false} {
			l, _ := rollbackLog(t)
			l.filled = l.size
			line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/io-err"})
			ff := &faultFile{
				File: l.file,
				onWrite: func(_ []byte, _ int64) (int, error, bool) {
					return 0, &os.PathError{Op: "write", Err: syscall.EIO}, true
				},
			}
			err := l.saveTo(ff, line, fill)
			if err == nil || spaceError(err) {
				t.Fatalf("fill=%t non-space write error = %v, want non-space error", fill, err)
			}
			if slices.Contains(ff.ops, "truncate") {
				t.Fatalf("fill=%t non-space write error triggered rollback: %v", fill, ff.ops)
			}
			if _, statErr := os.Stat(l.reserves.general.path); statErr != nil {
				t.Fatalf("fill=%t general reserve released after I/O error: %v", fill, statErr)
			}
		}
	})

	t.Run("record write frees unused zero tail before reserve", func(t *testing.T) {
		t.Parallel()
		l, _ := rollbackLog(t)
		seedSize := l.size
		if _, err := l.file.WriteAt(make([]byte, 8192), seedSize); err != nil {
			t.Fatal(err)
		}
		l.filled = seedSize + 8192
		line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/tail-free"})
		ff := &faultFile{
			File: l.file,
			onWrite: func(_ []byte, _ int64) (int, error, bool) {
				info, err := l.file.Stat()
				if err != nil {
					return 0, err, true
				}
				if info.Size() > seedSize {
					return 0, &os.PathError{Op: "write", Err: fullDisk()}, true
				}
				return 0, nil, false
			},
		}
		if err := l.saveTo(ff, line, true); err != nil {
			t.Fatalf("saveTo after freeing zero tail: %v", err)
		}
		wantOps := []string{"write", "truncate", "sync", "write"}
		if !slices.Equal(ff.ops, wantOps) {
			t.Fatalf("file ops = %v, want %v", ff.ops, wantOps)
		}
		if _, err := os.Stat(l.reserves.general.path); err != nil {
			t.Fatalf("general reserve released when freeing zero tail sufficed: %v", err)
		}
	})
}

// A batch sync that returns disk full enters replacement and keeps the general
// reserve across writer, archive receipt and eviction paths.
func TestSyncDiskFullReplacesFileAcrossPaths(t *testing.T) {
	t.Parallel()
	newSyncFailLog := func(t *testing.T) *securityLog {
		t.Helper()
		dir := t.TempDir()
		cfg := small(Storage{Refuse: true, Reserve: 64 << 10})
		failSync := false
		cfg.syncFile = func(file *os.File) error {
			if failSync {
				return fullDisk()
			}
			return syncActive(file)
		}
		l := newLog(filepath.Join(dir, LogFile("orders")), cfg)
		if err := l.open(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if l.file != nil {
				_ = l.file.Close()
			}
		})
		if err := os.WriteFile(l.reserves.general.path, make([]byte, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
		failSync = true
		return l
	}

	t.Run("writer batch", func(t *testing.T) {
		t.Parallel()
		l := newSyncFailLog(t)
		line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/w"})
		if err := l.write([]entry{{line: line}}); err == nil {
			t.Fatal("write succeeded with failing sync")
		}
		if got := l.currentHealth(); got != healthDown {
			t.Fatalf("health = %d, want healthDown (%d)", got, healthDown)
		}
		if _, err := os.Stat(l.reserves.general.path); err != nil {
			t.Fatalf("general reserve released on sync error: %v", err)
		}
	})

	t.Run("archive receipt", func(t *testing.T) {
		t.Parallel()
		l := newSyncFailLog(t)
		l.moveHealth(healthWriting, healthFull)
		retryLater(l)
		line := appendRecord(nil, &record{Kind: kindArchived})
		if err := l.writeReceipt(entry{line: line, receipt: true}); err == nil {
			t.Fatal("writeReceipt succeeded with failing sync")
		}
		if got := l.currentHealth(); got != healthDown {
			t.Fatalf("health = %d, want healthDown (%d)", got, healthDown)
		}
		if _, err := os.Stat(l.reserves.general.path); err != nil {
			t.Fatalf("general reserve released on receipt sync error: %v", err)
		}
	})

	t.Run("eviction receipt", func(t *testing.T) {
		t.Parallel()
		l := newSyncFailLog(t)
		l.moveHealth(healthWriting, healthNoSpace)
		retryLater(l)
		line := appendRecord(nil, &record{Kind: kindEvicted})
		if err := l.writeEviction(entry{line: line}); err == nil {
			t.Fatal("writeEviction succeeded with failing sync")
		}
		if got := l.currentHealth(); got != healthDown {
			t.Fatalf("health = %d, want healthDown (%d)", got, healthDown)
		}
		if _, err := os.Stat(l.reserves.general.path); err != nil {
			t.Fatalf("general reserve released on eviction sync error: %v", err)
		}
	})
}
