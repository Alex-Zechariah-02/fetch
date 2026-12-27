// An archive folder whose files cannot be listed is not usable: its budget
// could not be enforced, so rotated files stay in the log folder instead.
// An archive folder this user cannot search does not stop rotation.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestArchiveProbeRefusesUnlistableFolder(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder's mode bits")
	}
	live, archive := t.TempDir(), t.TempDir()
	l := &securityLog{path: filepath.Join(live, "orders-security.log")}
	r := newArchiver(l, Storage{Archive: archive})
	if err := r.probe(t.Context()); err != nil {
		t.Fatalf("a writable, listable archive folder failed the probe: %v", err)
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
	if err := r.probe(t.Context()); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("the probe of an archive folder that cannot be listed: %v, want %v", err, os.ErrPermission)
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
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), small(Storage{Archive: archive, ArchiveBytes: 1 << 30, MinFree: 1}))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	for range 4 * logFiles {
		if err := admit(l, strings.Repeat("M", 4096)); err != nil {
			t.Fatalf("%v", err)
		}
	}
	files, err := securitylog.Scan(dir, "orders-security.log")
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(files) == 0 {
		t.Fatal("no rotated file in the log folder")
	}
}

// A FIFO named like a packed rotation is not a rotated file: listing it
// would open it, and opening a FIFO with no writer blocks for good.
func TestListingSkipsSpecialFiles(t *testing.T) {
	t.Parallel()
	live, archive := t.TempDir(), t.TempDir()
	name := "orders-security-2026-01-01T00-00-00.000.log"
	if err := os.WriteFile(filepath.Join(live, name), []byte(`{"kind":"request.admitted","time":"2026-01-01T00:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(archive, name+securitylog.PackedSuffix), 0o600); err != nil {
		t.Fatal(err)
	}
	type result struct {
		files []securitylog.File
		err   error
	}
	listed := make(chan result, 1)
	go func() {
		files, err := rotatedFiles(t.Context(), filepath.Join(live, "orders-security.log"), archive)
		listed <- result{files, err}
	}()
	select {
	case got := <-listed:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if len(got.files) != 1 || got.files[0].Dir != live {
			t.Fatalf("rotatedFiles = %v, want the one rotated file of the log folder", got.files)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("rotatedFiles gave no answer within 5 seconds: a special file blocked the listing")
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
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), small(Storage{Archive: archive, ArchiveBytes: 1 << 30, MinFree: 1}))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	for range 4 * logFiles {
		if err := admit(l, strings.Repeat("M", 4096)); err != nil {
			t.Fatalf("%v", err)
		}
	}
	files, err := securitylog.Scan(dir, "orders-security.log")
	if err != nil {
		t.Fatalf("%v", err)
	}
	if len(files) == 0 {
		t.Fatal("no rotated file in the log folder")
	}
}

// A path through a link names the link target's parent after "..", not the
// folder the link sits in: the archive is another folder, so its files are
// listed and evicted.
func TestSameFolderFollowsLinks(t *testing.T) {
	t.Parallel()
	live, other := t.TempDir(), t.TempDir()
	child := filepath.Join(other, "child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(child, filepath.Join(live, "link")); err != nil {
		t.Fatal(err)
	}
	archive := live + "/link/.."
	same, err := securitylog.SameFolder(archive, live)
	if err != nil || same {
		t.Fatalf("sameFolder(%q, %q) = %v, %v; want false, nil", archive, live, same, err)
	}
}
