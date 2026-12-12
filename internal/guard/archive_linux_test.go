// An archive folder whose files cannot be listed is not usable: its budget
// could not be enforced, so rotated files stay in the log folder instead.
// An archive folder this user cannot search does not stop rotation.

package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchiveProbeRefusesUnlistableFolder(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder's mode bits")
	}
	live, archive := t.TempDir(), t.TempDir()
	l := &securityLog{path: filepath.Join(live, "orders-security.log")}
	r := newArchiver(l, Storage{Archive: archive}, defaultReservePause)
	if !r.probe() {
		t.Fatal("a writable, listable archive folder failed the probe")
	}
	// Write and search, no read: a file can be created and removed, not listed.
	if err := os.Chmod(archive, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(archive, 0o700); err != nil {
			t.Error(err)
		}
	})
	if r.probe() {
		t.Fatal("an archive folder that cannot be listed passed the probe")
	}
}

func TestRotationSkipsUnsearchableArchive(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder's mode bits")
	}
	dir := t.TempDir()
	archive := filepath.Join(dir, "archive")
	if err := os.Mkdir(archive, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(archive, 0o700); err != nil {
			t.Error(err)
		}
	})
	l, err := openLog(filepath.Join(dir, "orders-security.log"), small(Storage{Archive: archive, ArchiveBytes: 1 << 30, MinFree: 1}))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	for range 4 * logFiles {
		if err := admit(l, strings.Repeat("M", 4096)); err != nil {
			t.Fatalf("%v", err)
		}
	}
	files, err := listRotated(dir, "orders-security.log")
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(files) == 0 {
		t.Fatal("no rotated file in the log folder")
	}
}

func TestRotationSkipsLoopedArchive(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := filepath.Join(dir, "first")
	second := filepath.Join(dir, "second")
	if err := os.Symlink(second, first); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first, second); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(first, "archive")
	l, err := openLog(filepath.Join(dir, "orders-security.log"), small(Storage{Archive: archive, ArchiveBytes: 1 << 30, MinFree: 1}))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	for range 4 * logFiles {
		if err := admit(l, strings.Repeat("M", 4096)); err != nil {
			t.Fatalf("%v", err)
		}
	}
	files, err := listRotated(dir, "orders-security.log")
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(files) == 0 {
		t.Fatal("no rotated file in the log folder")
	}
}
