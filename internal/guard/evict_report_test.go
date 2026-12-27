// What the operator reads of a failed eviction: the failure that ends a pass
// names its file and the archiver prints it once; an unreadable file's error
// stays unwrapped, since the pass keeps that file and prints it as kept.

package guard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
	"github.com/Alex-Zechariah-02/apiward/securitylog/securitylogtest"
)

func TestEvictionErrorNamesFile(t *testing.T) {
	t.Parallel()
	f := securitylog.File{Name: "a.log.gz"}
	refused := errors.New("record refused")
	var named evictError
	if err := evictionError(f, refused); !errors.As(err, &named) || named.name != "a.log.gz" || !errors.Is(err, refused) {
		t.Errorf("evictionError(%q, refused) = %v, want an evictError naming the file and wrapping the cause", f.Name, err)
	}
	unreadable := fmt.Errorf("%w: not gzip", securitylog.ErrUnreadable)
	if err := evictionError(f, unreadable); errors.As(err, &named) || !errors.Is(err, securitylog.ErrUnreadable) {
		t.Errorf("evictionError(%q, unreadable) = %v, want the unreadable error unwrapped", f.Name, err)
	}
	if err := evictionError(f, nil); err != nil {
		t.Errorf("evictionError(%q, nil) = %v, want nil", f.Name, err)
	}
}

// Serial: captureStderr swaps the process's os.Stderr.
// One pass names the unreadable file that it keeps, then the file whose
// eviction record the closed log refuses, each on one line.
func TestPassPrintsEachFailedEviction(t *testing.T) {
	l, dir := archived(t, logSettings(Storage{ArchiveBytes: 1 << 30}))
	waitUntil(t, "the first pass, which makes the archive folder", func() bool { return l.archive.free.Load() != nil })
	l.close()
	// Re-acquire ownership for the synthetic post-close pass() call so the test
	// exercises the closed-writer eviction refusal rather than the released-owner guard.
	owner, err := securitylog.Own(l.path)
	if err != nil {
		t.Fatal(err)
	}
	l.owner = owner
	t.Cleanup(func() { _ = owner.Close() })
	archive := filepath.Join(dir, "archive")
	src := filepath.Join(t.TempDir(), securitylogtest.Packed().Name)
	if err := os.WriteFile(src, []byte(securitylogtest.Packed().Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pack(t.Context(), src, archive, 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(archive, "orders-security-2026-01-01T00-00-00.000.log.gz"), []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := rotatedFiles(t.Context(), l.path, archive)
	if err != nil || len(files) != 2 {
		t.Fatalf("rotated files %v, error %v; want 2", files, err)
	}
	_, unreadable := stored(t.Context(), opened(t, archive), files[0])
	refused := l.archive.evict(t.Context(), files[1], "archive_budget", 0)
	if unreadable == nil || refused == nil {
		t.Fatalf("unreadable file: %v, refused record: %v; want two errors", unreadable, refused)
	}
	l.archive.budget = 1
	got := captureStderr(t, func() { l.archive.pass(t.Context()) })
	want := fmt.Sprintf("security log file %s kept: %v: %v\nsecurity log file %s not evicted yet: %v\n",
		files[0].Name, securitylog.ErrUnreadable, unreadable, files[1].Name, refused)
	if got != want {
		t.Fatalf("the pass printed %q, want %q", got, want)
	}
}
