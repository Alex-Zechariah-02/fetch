// A replaced active file stays, and an archived original stays without ownership.

package guard

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestRecoveryPreservesSubstitutedActive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fresh bool
	}{
		{name: "fresh empty active", fresh: true},
		{name: "nonempty active", fresh: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, LogFile("orders"))
			l, err := openLog(t.Context(), path, logSettings(Storage{}))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(l.close)
			if tc.fresh {
				l.fresh = true
			} else {
				if err := l.commit(t.Context(), &record{Kind: kindHandled}); err != nil {
					t.Fatal(err)
				}
				l.fresh = false
			}
			if err := l.file.Close(); err != nil {
				t.Fatal(err)
			}
			l.file = nil
			moved := filepath.Join(dir, "moved-original.log")
			if err := os.Rename(path, moved); err != nil {
				t.Fatal(err)
			}
			const foreign = "foreign-guard-content\n"
			if err := os.WriteFile(path, []byte(foreign), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := l.reopen(); err == nil {
				t.Fatal("reopen succeeded on substituted active file, want error")
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("substituted active file missing: %v", err)
			}
			if string(got) != foreign {
				t.Fatalf("substituted active file content = %q, want %q", string(got), foreign)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(moved, path); err != nil {
				t.Fatal(err)
			}
			if err := l.reopen(); err != nil {
				t.Fatalf("reopen after restoring original: %v", err)
			}
		})
	}
}

func TestArchiveReleaseChecksOwnerBeforeRemove(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, LogFile("orders"))
	archive := filepath.Join(dir, "archive")
	l, err := openLog(t.Context(), path, logSettings(Storage{Archive: archive}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	if !l.archive.halt(haltWait) {
		t.Fatal(errArchiverBusy)
	}
	rot := securitylog.RotatedName(l.path, time.Now().UTC().Add(-time.Minute))
	content := []byte("{\"seq\":1,\"time\":\"2026-12-27T00:00:00Z\",\"kind\":\"request.handled\"}\n")
	if err := os.WriteFile(rot, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	placedCopy, err := pack(rot, archive, unboundedArchive)
	if err != nil {
		t.Fatal(err)
	}
	origInfo, err := os.Lstat(rot)
	if err != nil {
		t.Fatal(err)
	}
	f := securitylog.File{Name: filepath.Base(rot), Dir: dir, Bytes: int64(len(content))}
	p := &recorded{
		state:    fileRecorded,
		size:     origInfo.Size(),
		changed:  origInfo.ModTime(),
		file:     origInfo,
		copy:     f.Plain() + securitylog.PackedSuffix,
		stored:   placedCopy.file,
		archived: true,
		digest:   placedCopy.Digest,
	}
	// Release ownership to simulate lost ownership before release().
	if err := l.owner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := l.archive.release(f, p); err == nil {
		t.Fatal("release succeeded after ownership was lost, want error")
	}
	if _, err := os.Stat(rot); err != nil {
		t.Fatalf("rotated source was removed despite lost ownership: %v", err)
	}
}
