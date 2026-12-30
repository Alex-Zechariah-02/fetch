// Helpers the security log tests share: logs opened under a fresh folder,
// their records read back, and the errors a full disk gives.

package guard

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// archived opens a log under a fresh folder that archives into its
// "archive" folder with s's other settings.
func archived(t *testing.T, cfg logConfig) (*securityLog, string) {
	t.Helper()
	dir := t.TempDir()
	cfg.storage.Archive = filepath.Join(dir, "archive")
	if cfg.storage.MinFree == 0 {
		cfg.storage.MinFree = 1 // a developer's full disk must not evict what a test counts
	}
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return l, dir
}

// small is the configuration of a log stored as s that rotates at 512 bytes.
func small(s Storage) logConfig {
	cfg := logSettings(s)
	cfg.limit = 512
	return cfg
}

// records reads every record of the log's files, plain or compressed.
func records(t *testing.T, dir string) []record {
	t.Helper()
	var all []record
	walkErr := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.Contains(path, "security") || strings.HasSuffix(path, ".reserve") || strings.HasSuffix(path, ".lock") || strings.HasSuffix(path, identitySuffix) {
			return err
		}
		file, err := os.Open(path)
		if err != nil {
			return err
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
		// A file closed without its trim keeps its zero-filled tail (fill.go).
		for line := range bytes.Lines(bytes.TrimRight(data, "\x00")) {
			var r record
			if err := json.Unmarshal(line, &r); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			all = append(all, r)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatal(walkErr)
	}
	return all
}

// halt ends l's own archiver, so the test alone drives one.
func halt(t *testing.T, l *securityLog) {
	t.Helper()
	l.archive.stop()
	select {
	case <-l.archive.ended():
	case <-time.After(10 * time.Second):
		t.Fatal("the archiver did not end")
	}
}

func count(rs []record, want kind) int {
	n := 0
	for _, r := range rs {
		if r.Kind == want {
			n++
		}
	}
	return n
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	limit := time.NewTimer(10 * time.Second)
	defer limit.Stop()
	for !done() {
		select {
		case <-tick.C:
		case <-limit.C:
			if !done() {
				t.Fatalf("timed out waiting for %s", what)
			}
			return
		}
	}
}

func admit(l *securityLog, method string) error {
	return l.commit(context.Background(), &record{Kind: "request.admitted", Method: method, Path: "/orders"})
}

// afterOpening is a log's syncFile that gives every sync after that of the opening
// to next.
func afterOpening(next func(*os.File) error) func(*os.File) error {
	var opened atomic.Bool
	return func(file *os.File) error {
		if opened.CompareAndSwap(false, true) {
			return syncActive(file)
		}
		return next(file)
	}
}

// retryNow ends the retry wait a failure started: the next ready tries at once. Only
// for a log whose writer does not run.
func retryNow(l *securityLog) {
	l.tried = time.Time{}
}

// retryLater holds off the retry a failure started until retryNow, so a slow
// host cannot let the log recover before a test sees it refuse.
func retryLater(l *securityLog) {
	l.tried = time.Now().Add(time.Hour)
}

// fullDisk is the error a write to a full disk gives on this system.
func fullDisk() error {
	if runtime.GOOS == "windows" {
		return syscall.Errno(112) // ERROR_DISK_FULL
	}
	return syscall.ENOSPC
}
