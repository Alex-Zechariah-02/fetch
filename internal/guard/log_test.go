// The security log's rotation, archive, eviction and recovery.

package guard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// A log past its size bound rotates; each rotated file is compressed into
// the archive, recorded, then deleted from the log folder, and a method of
// any length is recorded at most maxMethod bytes long.
func TestLogRotates(t *testing.T) {
	l, dir := archived(t, small(Storage{ArchiveBytes: 1 << 30}))
	for range 4 * logFiles {
		if err := admit(l, strings.Repeat("M", 4096)); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "the archive", func() bool {
		files, err := securitylog.Scan(dir, "orders-security.log")
		if err != nil {
			t.Fatal(err)
		}
		return len(files) == 0
	})
	l.close()
	packed, err := securitylog.Scan(filepath.Join(dir, "archive"), "orders-security.log")
	if err != nil || len(packed) < 2 {
		t.Fatalf("%d archived files (%v)", len(packed), err)
	}
	all := records(t, dir)
	if count(all, "log.archived") != len(packed) {
		t.Fatalf("%d log.archived records for %d files", count(all, "log.archived"), len(packed))
	}
	for _, r := range all {
		if len(r.Method) > maxMethod {
			t.Fatalf("method of %d bytes", len(r.Method))
		}
	}
}

// An API upgraded from an earlier version holds <log>.1 to .7; at start
// they are compressed into the archive, recorded and deleted.
func TestLogUpgradesEarlierFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "orders-security.log")
	for n := 1; n <= 3; n++ {
		line := appendRecord(nil, &record{Seq: uint64(n), Time: time.Now().UTC(), Kind: "request.admitted", Path: "/orders"})
		if err := os.WriteFile(fmt.Sprintf("%s.%d", path, n), line, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := openLog(t.Context(), path, logSettings(Storage{Archive: filepath.Join(dir, "archive"), ArchiveBytes: 1 << 30, MinFree: 1}))
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the earlier files archived", func() bool {
		files, err := securitylog.Scan(dir, "orders-security.log")
		if err != nil {
			t.Fatal(err)
		}
		return len(files) == 0
	})
	l.close()
	archived, err := securitylog.Scan(filepath.Join(dir, "archive"), "orders-security.log")
	if err != nil || len(archived) != 3 || count(records(t, dir), "log.archived") != 3 {
		t.Fatalf("%d archived files, %d records (%v)", len(archived), count(records(t, dir), "log.archived"), err)
	}
}

// A log reopened over a zero tail, as a stopped process leaves its zero-filled
// file, continues at its last record, and a closed log holds no zeros.
func TestLogZeroTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders.log")
	first := appendRecord(nil, &record{Seq: 1, Kind: "request.admitted", Path: "/orders"})
	if err := os.WriteFile(path, append(first, make([]byte, 4096)...), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.commit(t.Context(), &record{Kind: "request.admitted", Path: "/orders"}); err != nil {
		t.Fatal(err)
	}
	l.close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if strings.ContainsRune(string(data), 0) || len(lines) != 2 || lines[0] != strings.TrimSuffix(string(first), "\n") {
		t.Fatalf("log after reopen: %q", data)
	}
}

// A rotation that cannot happen (refuse mode, log folder full) keeps the
// log writing to its active file up to twice its bound; then records are
// refused until files are moved away, and writing resumes without a restart.
func TestLogRotationFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "orders-security.log")
	const bound = 512
	cfg := logSettings(Storage{Refuse: true})
	cfg.limit = bound
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	// The folder holds a full set of rotated files already.
	for i := range logFiles {
		name := securitylog.RotatedName(path, time.Now().Add(-time.Duration(i+1)*time.Hour))
		if err := os.WriteFile(name, make([]byte, bound), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for l.written.Load() < 2*bound-300 {
		if err := admit(l, "GET"); err != nil {
			t.Fatalf("a commit while the rotation fails: %v", err)
		}
	}
	var refused error
	for range 40 {
		if refused = admit(l, "GET"); refused != nil {
			break
		}
	}
	if refused == nil {
		t.Fatal("commits past twice the bound were admitted")
	}
	moved, err := securitylog.Scan(dir, "orders-security.log")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range moved {
		if err := os.Remove(f.Path()); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "writing again", func() bool { return admit(l, "GET") == nil })
}

// Over the archive's bound the oldest archived file is deleted only after a
// log.evicted record naming it, and no file a record names remains.
func TestLogEvictsRecordedFirst(t *testing.T) {
	l, dir := archived(t, small(Storage{ArchiveBytes: 1}))
	for range 6 * logFiles {
		if err := admit(l, strings.Repeat("M", 2048)); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "an eviction", func() bool { return l.archive.evictions.Load() >= 2 })
	l.close()
	all := records(t, dir)
	evicted := map[string]bool{}
	for _, r := range all {
		if r.Kind == "log.evicted" && r.Digest != "" && r.Reason == "archive_budget" {
			evicted[r.File] = true
		}
	}
	// Files holding earlier eviction records are evicted too (a 1-byte
	// budget keeps nothing), so at least the latest record remains.
	if len(evicted) < 1 {
		t.Fatal("no eviction record")
	}
	for name := range evicted {
		if _, err := os.Stat(filepath.Join(dir, "archive", name+securitylog.PackedSuffix)); err == nil {
			t.Fatalf("%s recorded as evicted but present", name)
		}
	}
}

// A failed write replaces the active file without a restart: the batch is
// refused, the next attempt opens a new file, and log.recovered names the
// suspect file; a full disk is waited out the same way.
func TestLogRecovers(t *testing.T) {
	for _, fault := range []string{"sync_failed", "storage_space"} {
		t.Run(fault, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { logRecovers(t, fault) })
		})
	}
}

func logRecovers(t *testing.T, fault string) {
	l, dir := archived(t, small(Storage{ArchiveBytes: 1 << 30}))
	if err := admit(l, "GET"); err != nil {
		t.Fatal(err)
	}
	if fault == "sync_failed" {
		// The file fails under the writer.
		if err := l.file.Close(); err != nil {
			t.Fatalf("fault setup closing log file: %v", err)
		}
	} else {
		// Only the writer touches the trouble state; nothing else runs now.
		if err := l.fail(&os.PathError{Op: "write", Err: fullDisk()}); !errors.Is(err, errLogFailed) {
			t.Fatalf("log failure response: %v", err)
		}
	}
	if err := admit(l, "GET"); err == nil {
		t.Fatal("a record admitted while the log could not write")
	}
	waitUntil(t, "writing again", func() bool { return admit(l, "GET") == nil })
	l.close()
	for _, r := range records(t, dir) {
		if r.Kind == "log.recovered" && r.Reason == fault {
			return
		}
	}
	t.Fatalf("no log.recovered record with reason %s", fault)
}

// The reserve file is made, released once, and made again after the refill pause.
func TestLogReserve(t *testing.T) {
	t.Parallel()
	l, _ := archived(t, small(Storage{ArchiveBytes: 1 << 30, Reserve: 64 << 10}))
	defer l.close()
	waitUntil(t, "the reserve", func() bool { _, err := os.Stat(l.reserves.general.path); return err == nil })
	if !l.releaseReserve() || l.releaseReserve() {
		t.Fatal("the reserve was not released exactly once")
	}
	// Date the release back, so the pause has passed without a wait.
	past := time.Now().Add(-defaultReservePause)
	l.reserves.general.released.Store(&past)
	l.archive.signal()
	waitUntil(t, "the reserve made again", func() bool { _, err := os.Stat(l.reserves.general.path); return err == nil })
}
