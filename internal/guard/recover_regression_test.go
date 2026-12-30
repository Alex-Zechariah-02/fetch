// Rotation and recovery preserve the active byte count and the original suspect.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestRotationDoesNotCountTheRenamedFileAsActive(t *testing.T) {
	t.Parallel()
	cfg := logSettings(Storage{})
	var l *securityLog
	var atOpen int64
	cfg.openFile = func(name string, flags int, mode os.FileMode) (*os.File, error) {
		if l.file == nil && l.written.Load() > 0 {
			atOpen = l.written.Load()
		}
		return os.OpenFile(name, flags, mode)
	}
	l = newLog(filepath.Join(t.TempDir(), LogFile("orders")), cfg)
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if l.file == nil {
			return
		}
		if err := l.file.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := l.write([]entry{{line: appendRecord(nil, &record{Kind: kindAdmitted})}}); err != nil {
		t.Fatal(err)
	}
	if err := l.rotate(); err != nil {
		t.Fatal(err)
	}
	if atOpen != 0 {
		t.Fatalf("opening a new file still counted %d bytes from the rotation as active", atOpen)
	}
}

func TestRecoveryAfterRotationReportsTheActiveFile(t *testing.T) {
	t.Parallel()
	for _, fault := range []struct {
		name   string
		err    error
		reason string
	}{
		{"space", fullDisk(), "storage_space"},
		{"sync", syscall.EIO, "sync_failed"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			dir := t.TempDir()
			l := newLog(filepath.Join(dir, LogFile("orders")), logSettings(Storage{}))
			if err := l.open(); err != nil {
				t.Fatal(err)
			}
			if err := l.write([]entry{{line: appendRecord(nil, &record{Kind: kindAdmitted})}}); err != nil {
				t.Fatal(err)
			}
			if err := l.rotate(); err != nil {
				t.Fatal(err)
			}
			if err := l.fail(fault.err); !errors.Is(err, errLogFailed) {
				t.Fatalf("log failure response: %v", err)
			}
			retryNow(l)
			if !l.ready() {
				t.Fatal("retry did not recover the log")
			}
			go l.run()
			l.close()
			got := recovered(t, dir)
			if got.Reason != fault.reason || got.Offset != 0 || (fault.name == "space" && got.File != "") {
				t.Fatalf("recovery after rotation: reason=%s file=%q offset=%d, want %s, offset 0 and no suspect for space recovery", got.Reason, got.File, got.Offset, fault.reason)
			}
		})
	}
}

func TestRecoveryKeepsOriginalSuspectAfterReplacementWriteFails(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := logSettings(Storage{})
	opens := 0
	cfg.openFile = func(name string, flags int, mode os.FileMode) (*os.File, error) {
		opens++
		file, err := os.OpenFile(name, flags, mode)
		if err != nil || opens != 2 {
			return file, err
		}
		if err := file.Close(); err != nil {
			return nil, err
		}
		return os.Open(name)
	}
	l := newLog(filepath.Join(dir, LogFile("orders")), cfg)
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	line := appendRecord(nil, &record{Kind: kindAdmitted})
	if err := l.write([]entry{{line: line}}); err != nil {
		t.Fatal(err)
	}
	if err := l.fail(syncError{syscall.EIO}); !errors.Is(err, errLogFailed) {
		t.Fatalf("log failure response: %v", err)
	}
	retryNow(l)
	if l.ready() {
		t.Fatal("first replacement acknowledged an unwritable log")
	}
	rotated, err := securitylog.Scan(dir, filepath.Base(l.path))
	if err != nil || len(rotated) != 1 {
		t.Fatalf("original suspect was not rotated: %v (%v)", rotated, err)
	}
	retryNow(l)
	if !l.ready() {
		t.Fatal("second replacement did not recover the log")
	}
	go l.run()
	l.close()
	got := recovered(t, dir)
	if got.File != rotated[0].Name || got.Offset != int64(len(line)) {
		t.Fatalf("second replacement reported suspect %q at %d, want %q at %d", got.File, got.Offset, rotated[0].Name, len(line))
	}
}

func TestEvictionWriteFailureRequiresReplacingTheLog(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := newLog(filepath.Join(dir, LogFile("orders")), logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	if err := l.file.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(l.path)
	if err != nil {
		t.Fatal(err)
	}
	l.file = file
	if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
		t.Fatalf("log failure response: %v", err)
	}
	line := appendRecord(nil, &record{Kind: kindEvicted})
	if err := l.writeEviction(entry{line: line}); err == nil {
		t.Fatal("eviction was acknowledged by a read-only file")
	}
	retryNow(l)
	if !l.ready() {
		if err := l.file.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("eviction write failure left the log unable to recover by replacing the file")
	}
	go l.run()
	l.close()
	if got := recovered(t, dir); got.Reason != "sync_failed" {
		t.Fatalf("eviction write failure recovered as %q, want sync_failed", got.Reason)
	}
}

// A record of the archiver fills the file, and the rotation after its save finds no
// space for the next file: the record is there and is not written again.
func TestSavedArchiverRecordIsWrittenOnce(t *testing.T) {
	t.Parallel()
	for of, write := range map[kind]func(*securityLog, entry) error{
		kindEvicted: (*securityLog).writeEviction, kindArchived: (*securityLog).writeReceipt,
	} {
		t.Run(string(of), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			refused := 0
			cfg := small(Storage{})
			cfg.openFile = func(name string, flags int, mode os.FileMode) (*os.File, error) {
				// The rotation tries once, and once more to go on without it.
				if flags&os.O_EXCL != 0 && refused < 2 {
					refused++
					return nil, fullDisk()
				}
				return os.OpenFile(name, flags, mode)
			}
			l := newLog(filepath.Join(dir, LogFile("orders")), cfg)
			if err := l.open(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if l.file != nil {
					if err := l.file.Close(); err != nil {
						t.Error(err)
					}
				}
			}()
			line := appendRecord(nil, &record{Kind: of, File: strings.Repeat("f", int(l.limit))})
			if err := write(l, entry{line: line}); err != nil {
				t.Errorf("the saved record was answered with %v", err)
			}
			if n := count(records(t, dir), of); n != 1 || refused != 2 || l.currentHealth() != healthNoSpace {
				t.Errorf("%d records after %d refused files in state %d, want one record and a log without space", n, refused, l.currentHealth())
			}
		})
	}
}

func recovered(t *testing.T, dir string) record {
	t.Helper()
	for _, r := range records(t, dir) {
		if r.Kind == kindRecovered {
			return r
		}
	}
	t.Fatal("no recovery record persisted")
	return record{}
}

func TestOpeningNewActiveFileRequiresDurableDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "absent", LogFile("orders"))
	cfg := logSettings(Storage{})
	cfg.openFile = func(_ string, flags int, mode os.FileMode) (*os.File, error) {
		return os.OpenFile(filepath.Join(dir, "detached"), flags, mode)
	}
	if os.PathSeparator == '\\' {
		t.Skip("Windows uses write-through rename instead of directory sync")
	}
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	err = l.openError()
	var missing *os.PathError
	if !l.unavailable() || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &missing) || filepath.Base(missing.Path) != "absent" {
		t.Fatalf("open acknowledged an active directory that could not be synced: %v", err)
	}
}

// Recovering from a failed file counts a recovery; recovering from no space
// does not, and a succeeding rotation clears a prior rotation failure.
func TestLogHealthRecoveryAndRotation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := logSettings(Storage{})
	cfg.limit = 1
	l := newLog(filepath.Join(dir, "orders-security.log"), cfg)
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	// Recovery replaces l.file, so the file to close is read at the end.
	defer func() {
		if err := l.file.Close(); err != nil {
			t.Error(err)
		}
	}()

	// healthRotating clears back to healthWriting on a succeeding rotation.
	if !l.moveHealth(healthWriting, healthRotating) {
		t.Fatal("failed to enter healthRotating")
	}
	if err := l.write([]entry{{line: []byte(`{"kind":"ok"}` + "\n")}}); err != nil {
		t.Fatalf("write with rotation: %v", err)
	}
	if got := l.currentHealth(); got != healthWriting {
		t.Fatalf("after succeeding rotation: health = %d, want healthWriting", got)
	}

	// healthNoSpace recovery resumes writing without incrementing recoveries.
	if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
		t.Fatalf("log failure response: %v", err)
	}
	retryNow(l)
	if !l.ready() || l.currentHealth() != healthWriting || l.recoveries.Load() != 0 {
		t.Fatalf("after no-space recovery: health=%d recoveries=%d", l.currentHealth(), l.recoveries.Load())
	}

	// healthDown recovery replaces the file and increments recoveries.
	if err := l.fail(errors.New("sync failed")); !errors.Is(err, errLogFailed) {
		t.Fatalf("log failure response: %v", err)
	}
	retryNow(l)
	if !l.ready() || l.currentHealth() != healthWriting || l.recoveries.Load() != 1 {
		t.Fatalf("after down recovery: health=%d recoveries=%d", l.currentHealth(), l.recoveries.Load())
	}
}
