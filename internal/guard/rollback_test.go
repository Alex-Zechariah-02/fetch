// Checked rollback on space failures: truncate to the last committed byte,
// sync, try the exact write without zero fill, and release the general reserve
// only after an exact write still lacks space; any rollback failure enters
// replacement.

package guard

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// faultFile wraps a real file and injects write, truncate and sync faults
// while recording the sequence of operations on it.
type faultFile struct {
	*os.File
	ops        []string
	onWrite    func(p []byte, off int64) (int, error, bool)
	onTruncate func(size int64) error
	onSync     func() error
}

func (f *faultFile) WriteAt(p []byte, off int64) (int, error) {
	label := "write"
	if len(p) > 0 && len(bytes.TrimRight(p, "\x00")) == 0 {
		label = "fill"
	}
	f.ops = append(f.ops, label)
	if f.onWrite != nil {
		if n, err, handled := f.onWrite(p, off); handled {
			return n, err
		}
	}
	return f.File.WriteAt(p, off)
}

func (f *faultFile) Truncate(size int64) error {
	f.ops = append(f.ops, "truncate")
	if f.onTruncate != nil {
		if err := f.onTruncate(size); err != nil {
			return err
		}
	}
	return f.File.Truncate(size)
}

func (f *faultFile) Sync() error {
	f.ops = append(f.ops, "sync")
	if f.onSync != nil {
		if err := f.onSync(); err != nil {
			return err
		}
	}
	return f.File.Sync()
}

func rollbackLog(t *testing.T) (*securityLog, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := logSettings(Storage{Reserve: 64 << 10})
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
	seed := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/seed"})
	if err := l.write([]entry{{line: seed}}); err != nil {
		t.Fatal(err)
	}
	return l, dir
}

// No space in the zero fill truncates and syncs back to the last committed
// byte, writes the batch at its exact size without zero-filling again, and
// leaves the general reserve intact.
func TestZeroFillNoSpaceWritesExactBeforeReserve(t *testing.T) {
	t.Parallel()
	l, _ := rollbackLog(t)
	seedSize := l.size
	l.filled = seedSize
	line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/exact"})
	bound := seedSize + int64(len(line)) + 64
	ff := &faultFile{
		File: l.file,
		onWrite: func(p []byte, off int64) (int, error, bool) {
			if off+int64(len(p)) <= bound {
				return 0, nil, false
			}
			// Simulate a partial zero write before the disk refuses the rest.
			if partial := bound - off; partial > 0 {
				if _, err := l.file.WriteAt(p[:partial], off); err != nil {
					t.Error(err)
				}
			}
			return 0, &os.PathError{Op: "write", Err: fullDisk()}, true
		},
	}
	batchSyncs := 0
	l.syncFile = func(file *os.File) error {
		batchSyncs++
		return file.Sync()
	}
	if err := l.saveTo(ff, line, true); err != nil {
		t.Fatalf("saveTo with room for exact write: %v", err)
	}
	wantOps := []string{"fill", "truncate", "sync", "write"}
	if !slices.Equal(ff.ops, wantOps) {
		t.Fatalf("file ops = %v, want %v", ff.ops, wantOps)
	}
	if batchSyncs != 1 {
		t.Fatalf("batch syncs = %d, want 1", batchSyncs)
	}
	if l.size != seedSize+int64(len(line)) || l.filled != l.size {
		t.Fatalf("size=%d filled=%d, want both %d", l.size, l.filled, seedSize+int64(len(line)))
	}
	if _, err := os.Stat(l.reserves.general.path); err != nil {
		t.Fatalf("general reserve was released before exact write: %v", err)
	}
	data, err := os.ReadFile(l.path)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) != l.size || !bytes.HasSuffix(data, line) || bytes.IndexByte(data, 0) >= 0 {
		t.Fatalf("file content after exact write: len=%d suffix=%t zeros=%d", len(data), bytes.HasSuffix(data, line), bytes.IndexByte(data, 0))
	}
}

// A failed sync after the rollback truncate never treats the file as usable,
// leaves the general reserve untouched, and enters replacement.
func TestRollbackFailedSyncReplacesFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fill    bool
		syncErr error
	}{
		{name: "after zero fill space failure", fill: true, syncErr: syscall.EIO},
		{name: "after record write space failure", fill: false, syncErr: syscall.EIO},
		{name: "rollback sync disk full", fill: false, syncErr: fullDisk()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l, dir := rollbackLog(t)
			seedSize := l.size
			l.filled = seedSize
			line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/fail-sync"})
			ff := &faultFile{
				File: l.file,
				onWrite: func(_ []byte, _ int64) (int, error, bool) {
					return 0, &os.PathError{Op: "write", Err: fullDisk()}, true
				},
				onSync: func() error {
					return tc.syncErr
				},
			}
			err := l.saveTo(ff, line, tc.fill)
			if err == nil {
				t.Fatal("saveTo succeeded after failed rollback sync")
			}
			if spaceError(err) {
				t.Fatalf("failed rollback sync classified as spaceError: %v", err)
			}
			if _, statErr := os.Stat(l.reserves.general.path); statErr != nil {
				t.Fatalf("general reserve released despite failed rollback sync: %v", statErr)
			}
			if failErr := l.fail(err); !errors.Is(failErr, errLogFailed) {
				t.Fatalf("fail response = %v, want %v", failErr, errLogFailed)
			}
			if got := l.currentHealth(); got != healthDown {
				t.Fatalf("health after failed rollback sync = %d, want healthDown (%d)", got, healthDown)
			}
			retryNow(l)
			if !l.ready() {
				t.Fatal("log did not replace file after failed rollback sync")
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

// When the exact write still lacks space, the writer releases the general
// reserve and retries at exact size without zero-fill; a further space failure
// repeats the checked rollback and enters healthNoSpace.
func TestExactWriteNoSpaceReleasesReserveThenEntersNoSpace(t *testing.T) {
	t.Parallel()
	t.Run("retry after reserve release skips zero fill", func(t *testing.T) {
		t.Parallel()
		l, _ := rollbackLog(t)
		seedSize := l.size
		l.filled = seedSize
		line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/after-reserve"})
		ff := &faultFile{
			File: l.file,
			onWrite: func(p []byte, off int64) (int, error, bool) {
				_, reserveErr := os.Stat(l.reserves.general.path)
				if reserveErr == nil || len(p) > len(line) {
					return 0, &os.PathError{Op: "write", Err: fullDisk()}, true
				}
				return 0, nil, false
			},
		}
		if err := l.saveTo(ff, line, true); err != nil {
			t.Fatalf("saveTo after releasing reserve: %v", err)
		}
		wantOps := []string{"fill", "truncate", "sync", "write", "truncate", "sync", "write"}
		if !slices.Equal(ff.ops, wantOps) {
			t.Fatalf("file ops = %v, want %v", ff.ops, wantOps)
		}
		if _, err := os.Stat(l.reserves.general.path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("general reserve survived exact-write space failure: %v", err)
		}
		if l.size != seedSize+int64(len(line)) || l.filled != l.size {
			t.Fatalf("size=%d filled=%d, want %d", l.size, l.filled, seedSize+int64(len(line)))
		}
	})

	t.Run("further space failure repeats rollback and enters no space", func(t *testing.T) {
		t.Parallel()
		l, _ := rollbackLog(t)
		seedSize := l.size
		l.filled = seedSize
		line := appendRecord(nil, &record{Kind: kindAdmitted, Path: "/still-full"})
		ff := &faultFile{
			File: l.file,
			onWrite: func(p []byte, off int64) (int, error, bool) {
				// Leave a partial dirty byte before failing to prove rollback trims it.
				if _, err := l.file.WriteAt([]byte("x"), off); err != nil {
					t.Error(err)
				}
				return 0, &os.PathError{Op: "write", Err: fullDisk()}, true
			},
		}
		err := l.saveTo(ff, line, true)
		if err == nil || !spaceError(err) {
			t.Fatalf("saveTo on persistent full disk = %v, want spaceError", err)
		}
		wantOps := []string{"fill", "truncate", "sync", "write", "truncate", "sync", "write", "truncate", "sync"}
		if !slices.Equal(ff.ops, wantOps) {
			t.Fatalf("file ops = %v, want %v", ff.ops, wantOps)
		}
		info, statErr := os.Stat(l.path)
		if statErr != nil || info.Size() != seedSize {
			t.Fatalf("file size after repeated rollback = %d (%v), want %d", info.Size(), statErr, seedSize)
		}
		if failErr := l.fail(err); !errors.Is(failErr, errLogFailed) {
			t.Fatalf("fail response = %v, want %v", failErr, errLogFailed)
		}
		if got := l.currentHealth(); got != healthNoSpace {
			t.Fatalf("health after persistent space failure = %d, want healthNoSpace (%d)", got, healthNoSpace)
		}
	})
}
