// Dedicated eviction reserve recovery when the security log has no disk space.

package guard

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// While the log refuses admissions for want of space (noSpace), an eviction
// record is written through the eviction reserve before its file is deleted,
// and admission stays refused until recovery writes log.recovered.
func TestGuardEvictionReserveRecoversFullDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, dir := archived(t, small(Storage{ArchiveBytes: 1 << 30, Reserve: 1 << 20}))
		defer l.close()

		for range 6 {
			if err := admit(l, strings.Repeat("M", 1024)); err != nil {
				t.Fatal(err)
			}
		}
		waitUntil(t, "archived files and both reserves", func() bool {
			archivedFiles, err := securitylog.Scan(filepath.Join(dir, "archive"), "orders-security.log")
			if err != nil && !os.IsNotExist(err) {
				t.Fatalf("listing the archive: %v", err)
			}
			_, err1 := os.Stat(filepath.Join(dir, "orders-security.reserve"))
			_, err2 := os.Stat(filepath.Join(dir, "orders-security.evict.reserve"))
			// The archiver reports the size after both files are there.
			return len(archivedFiles) >= 1 && err1 == nil && err2 == nil && l.archive.held.Load() == 1<<20
		})

		// Simulate another writer taking the general reserve's space so noSpace is set.
		if err := os.Remove(filepath.Join(dir, "orders-security.reserve")); err != nil && !os.IsNotExist(err) {
			t.Fatalf("removing the reserve: %v", err)
		}
		if err := l.fail(&os.PathError{Op: "write", Err: fullDisk()}); !errors.Is(err, errLogFailed) {
			t.Fatalf("log failure response: %v", err)
		}
		if err := admit(l, "GET"); err == nil {
			t.Fatal("admission succeeded while noSpace was set")
		}

		// Wake the archiver: it must record log.evicted via the eviction reserve
		// and delete the evicted file while noSpace is still set.
		l.archive.signal()
		synctest.Wait()
		if n := l.archive.evictions.Load(); n < 1 || !l.unavailable() {
			t.Fatalf("%d evictions under noSpace, unavailable %t; want one before the recovery", n, l.unavailable())
		}

		if _, err := os.Stat(filepath.Join(dir, "orders-security.evict.reserve")); !os.IsNotExist(err) {
			t.Fatalf("eviction reserve still exists after eviction under noSpace: %v", err)
		}

		waitUntil(t, "admission to resume after recovery", func() bool {
			return admit(l, "GET") == nil
		})
		l.close()

		all := records(t, dir)
		if count(all, "log.evicted") < 1 {
			t.Fatal("no log.evicted record written")
		}
		if count(all, "log.recovered") < 1 {
			t.Fatal("no log.recovered record written")
		}
	})
}

// Under noSpace the archiver evicts one file per failed write, so a full
// disk costs the oldest file, not the whole history, before the writer tries
// again.
func TestGuardNoSpaceEvictsOneFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l, dir := archived(t, small(Storage{ArchiveBytes: 1 << 30, Reserve: 1 << 20}))
		defer l.close()

		for range 10 {
			if err := admit(l, strings.Repeat("M", 1024)); err != nil {
				t.Fatal(err)
			}
		}
		waitUntil(t, "three archived files and the eviction reserve", func() bool {
			archivedFiles, err := securitylog.Scan(filepath.Join(dir, "archive"), "orders-security.log")
			if err != nil && !os.IsNotExist(err) {
				t.Fatalf("listing the archive: %v", err)
			}
			_, err = os.Stat(filepath.Join(dir, "orders-security.evict.reserve"))
			return len(archivedFiles) >= 3 && err == nil
		})

		if err := l.fail(&os.PathError{Op: "write", Err: fullDisk()}); !errors.Is(err, errLogFailed) {
			t.Fatalf("log failure response: %v", err)
		}
		waitUntil(t, "an eviction under noSpace", func() bool {
			return l.archive.evictions.Load() >= 1
		})
		waitUntil(t, "the writer to try again", func() bool {
			return admit(l, "GET") == nil
		})
		if n := l.archive.evictions.Load(); n != 1 {
			t.Fatalf("%d files evicted before the writer tried again, want 1", n)
		}
	})
}

func TestFailedEvictionLeavesPressurePending(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := logSettings(Storage{Archive: filepath.Join(dir, "archive")})
	l := newLog(filepath.Join(dir, "orders-security.log"), cfg)
	if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
		t.Fatalf("log failure result: %v", err)
	}
	if health := l.currentHealth(); health != healthNoSpace {
		t.Fatalf("log health %v, want no space", health)
	}

	path := securitylog.RotatedName(l.path, time.Unix(0, 0)) + ".gz"
	if err := os.WriteFile(path, []byte("invalid archive metadata"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := rotatedFiles(t.Context(), l.path, "")
	if err != nil || len(files) != 1 || !files[0].Packed {
		t.Fatalf("rotated files %v, error %v", files, err)
	}
	r := newArchiver(l, cfg.storage)
	r.pass(t.Context())
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("failed eviction removed its file: %v", err)
	}
	if r.spaceSeen >= l.spaceFails.Load() {
		t.Fatalf("a failed eviction answered %d of %d refused writes", r.spaceSeen, l.spaceFails.Load())
	}
	// A failure's recovery between the counter reads can leave seen above the failures.
	if selected := r.underPressure(files, 2); selected != (securitylog.Choice{}) {
		t.Fatalf("an answered failure left selection %+v, want nothing", selected)
	}
}

func TestMakeReserveNeverTruncatesInPlace(t *testing.T) {
	dir := t.TempDir()
	reserve := filepath.Join(dir, "orders-security.reserve")
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(victim, reserve+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := securitylog.MakeReserve(t.Context(), reserve, 4096); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep-me" {
		t.Fatalf("makeReserve overwrote linked .tmp target in place: got %d bytes (%q), want \"keep-me\"", len(got), got[:min(len(got), 16)])
	}
}

// An existing reserve counts the bytes it actually holds, not its configured size.
func TestKeepReserveCountsExistingFileSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := logSettings(Storage{Archive: filepath.Join(dir, "archive"), Reserve: 1})
	l := newLog(filepath.Join(dir, "orders-security.log"), cfg)
	if err := os.WriteFile(l.reserves.general.path, []byte("12345678901234567"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := newArchiver(l, cfg.storage)
	r.pass(t.Context())
	if got := r.held.Load(); got != 17 {
		t.Fatalf("log_reserve_bytes = %d, want the file's 17 bytes", got)
	}
}

// A missing reserve is nothing to release; any other remove error is reported.
func TestReleaseReserveReportsRemoveError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "orders-security.reserve")
	l := &securityLog{reserves: &reserves{general: reserveFile{path: path, label: "reserve"}}}
	output := captureStderr(t, func() {
		if l.releaseReserve() {
			t.Error("a missing reserve released")
		}
	})
	if output != "" {
		t.Fatalf("a missing reserve reported %q, want silence", output)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "held"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	output = captureStderr(t, func() {
		if l.releaseReserve() {
			t.Error("an unremovable reserve released")
		}
	})
	if !strings.Contains(output, "security log reserve not released yet:") {
		t.Fatalf("remove error reported %q, want a release failure", output)
	}
}

// Serial: captureStderr swaps the process's os.Stderr.
func TestCaptureStderrHoldsLongOutput(t *testing.T) {
	want := strings.Repeat("x", 1<<20)
	got := captureStderr(t, func() {
		if _, err := os.Stderr.WriteString(want); err != nil {
			t.Error(err)
		}
	})
	if got != want {
		t.Fatalf("captured %d bytes, want %d", len(got), len(want))
	}
}

func captureStderr(t *testing.T, run func()) string {
	t.Helper()
	// Serial through the process's os.Stderr: t.Setenv refuses a parallel caller.
	t.Setenv("GUARD_CAPTURE_STDERR", "1")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	var out []byte
	read := make(chan error, 1)
	go func() {
		data, err := io.ReadAll(reader)
		out = data
		read <- err
	}()
	old, lines := os.Stderr, stderr
	os.Stderr, stderr = writer, &printer{out: writer}
	defer func() { os.Stderr, stderr = old, lines }()
	run()
	Flush(10 * time.Second)
	os.Stderr, stderr = old, lines
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-read; err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return string(out)
}
