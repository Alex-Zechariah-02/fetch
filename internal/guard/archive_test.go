// Archiver durability and state checks: temp file cleanup on rename failure
// and single-source-of-truth archive usability tracking.

package guard

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// When archiving into the archive folder fails, usability flips to false in
// one place so a subsequent recovery transition is detected rather than lost.
func TestArchiverFailureSyncsUsabilityState(t *testing.T) {
	t.Parallel()
	live := t.TempDir()
	archive := filepath.Join(t.TempDir(), "archive")
	src := filepath.Join(live, "orders-security-2026-01-01T00-00-00.000.log")
	if err := os.WriteFile(src, []byte(`{"kind":"request.admitted","time":"2026-01-01T00:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A file holds the archive folder's name, so the copy fails inside r.archive.
	if err := os.WriteFile(archive, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l := &securityLog{path: filepath.Join(live, "orders-security.log")}
	r := newArchiver(l, Storage{Archive: archive})
	f := securitylog.File{Name: filepath.Base(src), Dir: live}
	if err := r.archive(t.Context(), f); err == nil {
		t.Fatal("archive succeeded without its folder")
	}
	if r.usable.Load() {
		t.Fatal("usable stayed true after archive failed")
	}
	if r.note(os.ErrPermission) {
		t.Fatal("note reported a second change after archive already marked unusable")
	}
	if !r.note(nil) {
		t.Fatal("note(nil) did not report recovery after archive failure")
	}
	if r.note(nil) {
		t.Fatal("note(nil) reported a second change when already usable")
	}
}

// An opener failure leaves the log unavailable, with its cause, and starts no archiver.
func TestLogOpenerErrorFailsOpen(t *testing.T) {
	t.Parallel()
	want := errors.New("opener refused")
	dir := t.TempDir()
	cfg := logSettings(Storage{Archive: filepath.Join(dir, "archive")})
	cfg.openFile = func(string, int, os.FileMode) (*os.File, error) {
		return nil, want
	}
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if _, running := l.view(); running != nil || !l.unavailable() || !errors.Is(l.openError(), want) {
		t.Fatalf("log with a failing opener: unavailable %t, archiver %t, cause %v, want %v", l.unavailable(), running != nil, l.openError(), want)
	}
}

// measure reads both free spaces even when archive shares live.
func TestMeasureRecordsBothFreeSpacesWhenSameDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := &securityLog{path: filepath.Join(dir, "orders-security.log")}
	r := newArchiver(l, Storage{Archive: dir})
	if err := r.measure(securitylog.DiskOf); err != nil {
		t.Fatal(err)
	}
	log, archive := r.free.Load().bytes()
	if log != archive || log <= 0 {
		t.Fatalf("log free %d, archive free %d, want both positive and equal", log, archive)
	}
}

func TestMeasureUsesOneObservationForEachDirectory(t *testing.T) {
	t.Parallel()
	for _, shared := range []bool{true, false} {
		t.Run(map[bool]string{true: "shared", false: "separate"}[shared], func(t *testing.T) {
			live := t.TempDir()
			archive := live
			if !shared {
				archive = t.TempDir()
			}
			l := &securityLog{path: filepath.Join(live, "orders-security.log")}
			r := newArchiver(l, Storage{Archive: archive})
			free := map[string]int64{live: 100}
			if !shared {
				free[archive] = 200
			}
			if err := r.measure(func(path string) (securitylog.Space, error) {
				free[path]--
				return securitylog.Space{Free: free[path]}, nil
			}); err != nil {
				t.Fatal(err)
			}
			wantArchive := int64(199)
			if shared {
				wantArchive = 99
			}
			logFree, archiveFree := r.free.Load().bytes()
			if logFree != 99 {
				t.Fatalf("live free bytes %d, want 99", logFree)
			}
			if archiveFree != wantArchive {
				t.Fatalf("archive free bytes %d, want %d", archiveFree, wantArchive)
			}
		})
	}
}

// A rotation named like a different file already archived keeps that file:
// store refuses to replace it, so the archive's records are not lost.
func TestArchiveKeepsDifferentFileOfSameName(t *testing.T) {
	t.Parallel()
	for _, packed := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "packed"}[packed], func(t *testing.T) {
			t.Parallel()
			other, live, archive := t.TempDir(), t.TempDir(), t.TempDir()
			name := "orders-security-2026-01-01T00-00-00.000.log"
			if err := os.WriteFile(filepath.Join(other, name), []byte(`{"kind":"request.admitted","time":"2026-01-01T00:00:00Z"}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := pack(t.Context(), filepath.Join(other, name), archive, unboundedArchive); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(filepath.Join(archive, name+securitylog.PackedSuffix))
			if err != nil {
				t.Fatal(err)
			}
			local := filepath.Join(live, name)
			if err := os.WriteFile(local, []byte(`{"kind":"request.refused","time":"2026-01-01T00:00:01Z"}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			file := name
			if packed {
				if _, err := pack(t.Context(), local, live, unboundedArchive); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(local); err != nil {
					t.Fatal(err)
				}
				file += securitylog.PackedSuffix
			}
			info, err := os.Stat(filepath.Join(live, file))
			if err != nil {
				t.Fatal(err)
			}
			f := securitylog.File{Name: file, Dir: live, Bytes: info.Size(), Packed: packed}
			r := newArchiver(&securityLog{path: filepath.Join(live, "orders-security.log")}, Storage{Archive: archive})
			if _, err := r.store(t.Context(), f, opened(t, r.dir)); err == nil {
				t.Fatal("store replaced a different archived file of the same name")
			}
			after, err := os.ReadFile(filepath.Join(archive, name+securitylog.PackedSuffix))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) {
				t.Fatal("archive file changed")
			}
		})
	}
}

// An archive folder spelled another way is still the log folder: the
// archiver must not publish a rotated file onto itself and delete the copy.
func TestArchiveAliasKeepsRotatedFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "orders-security.log")
	cfg := logSettings(Storage{})
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	writeRotation(t, dir, "orders-security.log.1")
	s := cfg.storage
	s.Archive = dir + string(filepath.Separator)
	r := newArchiver(l, s)
	r.pass(t.Context())
	r.pass(t.Context())
	if _, err := os.Stat(filepath.Join(dir, "orders-security.log.1"+securitylog.PackedSuffix)); err != nil {
		t.Fatalf("rotated file compressed in the log folder was deleted: %v", err)
	}
}

// A folder identity that cannot be read is an error, not a different
// folder; only a spelling already equal answers same without a stat.
func TestSameFolderUnknownIdentity(t *testing.T) {
	t.Parallel()
	t.Run("spelled", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		same, err := securitylog.SameFolder(dir, dir+string(filepath.Separator))
		if err != nil || !same {
			t.Fatalf("sameFolder(%q, %q) = %v, %v; want true, nil", dir, dir+string(filepath.Separator), same, err)
		}
	})
	t.Run("unknown", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "missing")
		if _, err := securitylog.SameFolder(t.TempDir(), p); err == nil {
			t.Fatal("sameFolder answered a folder it cannot read without an error")
		}
	})
}
