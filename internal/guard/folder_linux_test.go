// A log folder the guard cannot list, on Linux where a folder can be
// writable but not readable: refuse mode keeps the active file instead of
// rotating blind, and the archiver reports a log folder listing failure.

//go:build linux

package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestRefuseModeKeepsActiveFileWhenFolderUnlisted(t *testing.T) {
	dir := t.TempDir()
	cfg := logSettings(Storage{Refuse: true})
	cfg.limit = 512
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	for l.written.Load() < cfg.limit {
		if err := admit(l, "GET"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rotated, err := securitylog.Scan(dir, "orders-security.log")
	if err != nil {
		t.Fatal(err)
	}
	if len(rotated) != 0 {
		t.Fatalf("rotated %d files although the folder could not be listed", len(rotated))
	}
}

func TestArchivePassReportsUnlistedFolder(t *testing.T) {
	l, dir := archived(t, small(Storage{ArchiveBytes: 1 << 30}))
	defer l.close()
	if !l.archive.halt(haltWait) {
		t.Fatal(errArchiverBusy)
	}
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	output := captureStderr(t, func() { l.archive.pass(t.Context()) })
	if !strings.Contains(output, "security log files not listed yet:") {
		t.Fatalf("an unlisted log folder reported %q, want a listing failure", output)
	}
}
