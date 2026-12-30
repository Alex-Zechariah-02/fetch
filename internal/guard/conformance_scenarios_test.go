// The shared conformance list's scenarios run against a live security log:
// an evicted file goes only after its synced record and a refused record
// keeps its file; a full disk while the log is down still evicts through
// the eviction reserve into the replacement file; a restart never writes a
// withdrawn eviction record but still evicts its file under the budget.

package guard

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
	"github.com/Alex-Zechariah-02/apiward/securitylog/securitylogtest"
)

// Every scenario in the shared list has a driver here and every driver a
// list entry; the map lives inside the test so neither side can drift.
func TestConformanceScenarios(t *testing.T) {
	t.Parallel()
	drivers := map[string]func(*testing.T){
		"evicted-before-unlink":   evictedBeforeUnlink,
		"full-disk-while-down":    fullDiskWhileDown,
		"restart-at-eviction":     restartAtEviction,
		"unreadable-file-kept":    unreadableFileKept,
		"unreadable-file-counted": unreadableFileCounted,
	}
	listed := map[string]bool{}
	for _, s := range securitylogtest.Scenarios() {
		listed[s.ID] = true
	}
	for id := range drivers {
		if !listed[id] {
			t.Errorf("driver %q is not in the shared list", id)
		}
	}
	for _, s := range securitylogtest.Scenarios() {
		drive, ok := drivers[s.ID]
		if !ok {
			t.Errorf("scenario %q has no driver", s.ID)
			continue
		}
		t.Run(s.ID, func(t *testing.T) { drive(t) })
	}
}

// evicted-before-unlink: the oldest archived file is deleted only after its
// synced record naming it, and an eviction the closed log refuses leaves
// its file in place.
func evictedBeforeUnlink(t *testing.T) {
	l, dir := archived(t, small(Storage{ArchiveBytes: 1 << 30}))
	defer l.close()
	for range 9 {
		if err := admit(l, strings.Repeat("M", 1024)); err != nil {
			t.Fatal(err)
		}
	}
	// A stop can come between a copy and the deletion of its source, so a copy alone
	// is not archived yet.
	waitUntil(t, "two archived files", func() bool {
		copied, err := securitylog.Scan(filepath.Join(dir, "archive"), securitylogtest.Active)
		waiting, liveErr := securitylog.Scan(dir, securitylogtest.Active)
		done := slices.DeleteFunc(copied, func(f securitylog.File) bool {
			return slices.ContainsFunc(waiting, func(w securitylog.File) bool { return w.Plain() == f.Plain() })
		})
		return err == nil && liveErr == nil && len(done) >= 2
	})
	halt(t, l)
	files, err := rotatedFiles(t.Context(), l.path, filepath.Join(dir, "archive"))
	if err != nil {
		t.Fatal(err)
	}
	var packed []securitylog.File
	for _, f := range files {
		if f.Archived {
			packed = append(packed, f)
		}
	}
	if len(packed) < 2 {
		t.Fatalf("%d archived files, want at least 2", len(packed))
	}
	f0, f1 := packed[0], packed[1]
	storedBytes, err := os.ReadFile(f0.Path())
	if err != nil {
		t.Fatal(err)
	}
	head, err := header(f0.Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.archive.evict(t.Context(), f0, "archive_budget", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f0.Path()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("evicted file still present: %v", err)
	}
	l.close()
	if err := l.archive.evict(t.Context(), f1, "archive_budget", 0); err == nil {
		t.Fatal("a closed log recorded an eviction")
	}
	if _, err := os.Stat(f1.Path()); err != nil {
		t.Fatalf("file deleted while its eviction record was refused: %v", err)
	}
	var evicted []record
	for _, r := range records(t, dir) {
		if r.Kind == kindEvicted {
			evicted = append(evicted, r)
		}
	}
	if len(evicted) != 1 {
		t.Fatalf("%d log.evicted records, want exactly 1", len(evicted))
	}
	sum := sha256.Sum256(storedBytes)
	e := evicted[0]
	if e.File != f0.Plain() || e.Bytes != int64(len(storedBytes)) || e.Digest != hex.EncodeToString(sum[:]) ||
		!e.First.Equal(head.First) || !e.Last.Equal(head.Last) || e.Reason != "archive_budget" || e.Target != targetArchive {
		t.Errorf("eviction record = %+v, want file %q, %d stored bytes and their SHA-256, the header's times, archive_budget, archive",
			e, f0.Plain(), len(storedBytes))
	}
}

// full-disk-while-down: a down log whose replacement cannot be opened for
// want of space releases the general reserve and counts a space failure; the
// archiver evicts through the eviction reserve into the replacement file,
// whose records name the replaced file, then the evicted file, then the end of
// the outage, then the admission.
func fullDiskWhileDown(t *testing.T) {
	// The writer meets both faults itself: after the next rotation the active
	// file opens read-only, so its next write fails; then the replacement file
	// cannot open while the eviction reserve exists.
	var fault atomic.Int32 // 0 none, 1 read-only next active file, 2 full disk
	cfg := small(Storage{ArchiveBytes: 1 << 30, Reserve: 1 << 20})
	cfg.openFile = func(name string, flags int, mode os.FileMode) (*os.File, error) {
		if filepath.Base(name) == securitylogtest.Active {
			if fault.CompareAndSwap(1, 2) {
				// Windows makes a new file writable whatever the flags say.
				file, err := os.OpenFile(name, flags, mode)
				if err != nil {
					return nil, err
				}
				if err := file.Close(); err != nil {
					return nil, err
				}
				return os.Open(name)
			}
			if _, err := os.Stat(evictReserveName(name)); err == nil && fault.Load() == 2 {
				return nil, &os.PathError{Op: "open", Path: name, Err: fullDisk()}
			}
		}
		return os.OpenFile(name, flags, mode)
	}
	l, dir := archived(t, cfg)
	defer l.close()
	for range 4 {
		if err := admit(l, strings.Repeat("M", 1024)); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "an archived file and both reserves", func() bool {
		files, err := securitylog.Scan(filepath.Join(dir, "archive"), securitylogtest.Active)
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("listing the archive: %v", err)
		}
		_, err1 := os.Stat(filepath.Join(dir, "orders-security.reserve"))
		_, err2 := os.Stat(filepath.Join(dir, "orders-security.evict.reserve"))
		return len(files) >= 1 && err1 == nil && err2 == nil
	})
	fault.Store(1)
	waitUntil(t, "a write to fail", func() bool { return admit(l, strings.Repeat("M", 1024)) != nil })
	waitUntil(t, "admission to resume after recovery", func() bool {
		return admit(l, "AFTER") == nil
	})
	if n := l.archive.evictions.Load(); n < 1 {
		t.Fatalf("%d evictions, want at least 1", n)
	}
	l.close()
	var paths []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.Contains(path, "security") || strings.HasSuffix(path, ".reserve") || strings.HasSuffix(path, identitySuffix) {
			return err
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var end, after uint64
	for _, path := range paths {
		var order []kind
		for _, r := range fileRecords(t, path) {
			switch {
			case r.Kind == kindAdmitted && r.Method == "AFTER":
				after = r.Seq
			case r.Kind == kindRecovered:
				end = r.Seq
				order = append(order, r.Kind)
			case r.Kind == kindEvicted:
				order = append(order, r.Kind)
			}
		}
		if want := []kind{kindRecovered, kindEvicted, kindRecovered}; slices.Contains(order, kindRecovered) && !slices.Equal(order, want) {
			t.Errorf("%s: records %v, want %v in that order", path, order, want)
		}
	}
	// The log recovers without the admission, and can have filled the file before it.
	if end == 0 || after <= end {
		t.Errorf("the outage ends with record %d and the admission is record %d, want it later", end, after)
	}
}

// fileRecords reads the records of one log file, plain or compressed, as
// records() does for the whole folder.
func fileRecords(t *testing.T, path string) []record {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var reader io.Reader = file
	if strings.HasSuffix(path, securitylog.PackedSuffix) {
		zr, err := gzip.NewReader(file)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		reader = zr
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	var rs []record
	for line := range bytes.Lines(bytes.TrimRight(data, "\x00")) {
		var r record
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		rs = append(rs, r)
	}
	return rs
}
