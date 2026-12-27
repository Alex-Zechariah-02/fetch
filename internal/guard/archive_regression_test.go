// Archive capacity, backlog reporting and copies left by an interrupted move.

package guard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestRefuseArchiveHonorsBudgetWithinOnePass(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, LogFile("orders"))
	cfg := logSettings(Storage{Refuse: true, ArchiveBytes: 300})
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	for i := 1; i <= 2; i++ {
		writeRotation(t, dir, fmt.Sprintf("orders-security.log.%d", i))
	}
	s := cfg.storage
	s.Archive = filepath.Join(dir, "archive")
	r := newArchiver(l, s)
	r.pass(t.Context())
	if got := r.stored.Load(); got <= 0 || got > r.budget {
		t.Errorf("refuse-mode pass published %d bytes, want one compressed file within the %d-byte budget", got, r.budget)
	}
	if files, err := securitylog.Scan(dir, filepath.Base(path)); err != nil || len(files) != 1 {
		t.Errorf("refuse-mode pass left %d rotations available in live, want 1: %v", len(files), err)
	}
}

func TestRotatedFilesPrefersLivePackedCopies(t *testing.T) {
	t.Parallel()
	live, archive := t.TempDir(), t.TempDir()
	for i := 1; i <= 24; i++ {
		name := fmt.Sprintf("orders-security.log.%d.gz", i)
		writeRotation(t, live, name)
		writeRotation(t, archive, name)
	}
	files, err := rotatedFiles(t.Context(), filepath.Join(live, LogFile("orders")), archive)
	if err != nil || len(files) != 24 {
		t.Fatalf("listed %d distinct rotations, want 24: %v", len(files), err)
	}
	for _, f := range files {
		if f.Dir != live {
			t.Fatalf("interrupted move of %s hid the live copy", f.Name)
		}
	}
}

func TestRefuseCapacityCountsOneRotationDuringPacking(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	limit := int64(32)
	for i := 1; i <= logFiles-2; i++ {
		name := filepath.Join(dir, fmt.Sprintf("orders-security.log.%d", i))
		if err := os.WriteFile(name, make([]byte, limit), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeRotation(t, dir, "orders-security.log.1.gz")
	l := &securityLog{path: filepath.Join(dir, LogFile("orders")), limit: limit}
	if full, err := l.folderFull(); err != nil || full {
		t.Fatalf("archiver's overlapping copy made a folder at its logical rotation bound appear full: %v (%v)", full, err)
	}
}

func writeRotation(t *testing.T, dir, name string) {
	t.Helper()
	data := appendRecord(nil, &record{Kind: kindAdmitted})
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableArchiveKeepsLocalMaintenance(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, LogFile("orders"))
	blocked := filepath.Join(dir, "archive-file")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Open without a background archiver so only this test's manual pass runs.
	cfg := logSettings(Storage{Reserve: 4096})
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	writeRotation(t, dir, "orders-security.log.1")
	s := cfg.storage
	s.Archive = blocked
	r := newArchiver(l, s)
	r.pass(t.Context())
	if r.usable.Load() {
		t.Fatal("unreadable archive still marked usable")
	}
	files, err := securitylog.Scan(dir, filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || !files[0].Packed {
		t.Fatalf("live rotations after pass = %+v, want one packed local file", files)
	}
	if r.held.Load() <= 0 {
		t.Fatalf("reserve bytes held = %d, want > 0", r.held.Load())
	}
}
