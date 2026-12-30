// An eviction that has to replace the active file: the replacement starts with the
// record that names the replaced file, and the log stays unavailable.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// suspectLog is a log whose active file holds one record and then failed a sync.
func suspectLog(t *testing.T, cfg logConfig) (*securityLog, int64) {
	t.Helper()
	l := newLog(filepath.Join(t.TempDir(), LogFile("orders")), cfg)
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if l.file != nil {
			if err := l.file.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	line := appendRecord(nil, &record{Kind: kindAdmitted})
	if err := l.write([]entry{{line: line}}); err != nil {
		t.Fatal(err)
	}
	if err := l.fail(syncError{syscall.EIO}); !errors.Is(err, errLogFailed) {
		t.Fatalf("log failure response: %v", err)
	}
	return l, int64(len(line))
}

func evictionLine() entry {
	return entry{line: appendRecord(nil, &record{Kind: kindEvicted})}
}

// rotatedName is the name of the log's only rotated file.
func rotatedName(t *testing.T, l *securityLog) string {
	t.Helper()
	files, err := securitylog.Scan(filepath.Dir(l.path), filepath.Base(l.path))
	if err != nil || len(files) != 1 {
		t.Fatalf("rotated files %v (%v), want one", files, err)
	}
	return files[0].Name
}

func TestEvictionNamesTheReplacedFileFirst(t *testing.T) {
	t.Parallel()
	for name, full := range map[string]func(t *testing.T, l *securityLog){
		"no space for the replacement file": func(t *testing.T, l *securityLog) {
			create := l.openFile
			l.openFile = func(string, int, os.FileMode) (*os.File, error) { return nil, fullDisk() }
			retryNow(l)
			if l.ready() {
				t.Fatal("the log recovered on a full disk")
			}
			l.openFile = create
		},
		"no space for its first record": func(t *testing.T, l *securityLog) {
			if err := l.replace(); err != nil {
				t.Fatal(err)
			}
			l.recordFailure(fullDisk())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, end := suspectLog(t, logSettings(Storage{}))
			full(t, l)
			if err := l.writeEviction(evictionLine()); err != nil {
				t.Fatal(err)
			}
			if !l.unavailable() {
				t.Error("the eviction alone made the log available")
			}
			retryNow(l)
			if !l.ready() {
				t.Fatal("the log did not recover")
			}
			got := fileRecords(t, l.path)
			if want := []kind{kindRecovered, kindEvicted, kindRecovered}; !slices.Equal(kindsOf(got), want) {
				t.Fatalf("the replacement holds %v, want %v", kindsOf(got), want)
			}
			if first, file := got[0], rotatedName(t, l); first.Reason != "sync_failed" || first.File != file || first.Offset != end {
				t.Errorf("the first record is %s of %q at %d, want sync_failed of %q at %d", first.Reason, first.File, first.Offset, file, end)
			}
			if last := got[2]; last.Reason != "storage_space" || last.File != "" || last.Offset != 0 {
				t.Errorf("the last record is %s of %q at %d, want storage_space without a file", last.Reason, last.File, last.Offset)
			}
			if n := l.recoveries.Load(); n != 1 {
				t.Errorf("%d replaced files counted, want 1", n)
			}
		})
	}
}

// Once the first replaced file is named, a failure of the eviction's own write
// makes the replacement the file in doubt.
func TestFailedEvictionNamesTheReplacement(t *testing.T) {
	t.Parallel()
	cfg := logSettings(Storage{})
	broken := false
	cfg.syncFile = func(file *os.File) error {
		if broken {
			return syscall.EIO
		}
		return syncActive(file)
	}
	l, _ := suspectLog(t, cfg)
	if err := l.writeEviction(evictionLine()); err != nil {
		t.Fatal(err)
	}
	first, end := rotatedName(t, l), l.size
	broken = true
	if err := l.writeEviction(evictionLine()); err == nil {
		t.Fatal("an eviction was acknowledged by a failed sync")
	}
	broken = false
	retryNow(l)
	if !l.ready() {
		t.Fatal("the log did not recover")
	}
	got := fileRecords(t, l.path)
	if len(got) != 1 || got[0].Reason != "sync_failed" || got[0].File == first || got[0].Offset != end {
		t.Fatalf("the second replacement holds %+v, want one record that names the first at %d", got, end)
	}
}
