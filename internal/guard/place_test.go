// Moving a compressed file into the archive records the original file's
// size and SHA-256 from its header, as compressing it does; a failed
// rename leaves a "<name>.<number>.tmp" copy that place removes.

package guard

import (
	"compress/gzip"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestPlaceRecordsUncompressedContent(t *testing.T) {
	t.Parallel()
	live, archive := t.TempDir(), t.TempDir()
	src := filepath.Join(live, "orders-security-2026-01-01T00-00-00.000.log")
	content := `{"kind":"request.admitted","time":"2026-01-01T00:00:00Z"}` + "\n" + `{"kind":"request.admitted","time":"2026-01-01T00:00:05Z"}` + "\n"
	if err := os.WriteFile(src, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	original, err := describe(t.Context(), src)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := pack(t.Context(), src, live, unboundedArchive)
	if err != nil {
		t.Fatal(err)
	}
	f := securitylog.File{Name: filepath.Base(src) + securitylog.PackedSuffix, Dir: live, Bytes: packed.Archived, Packed: true}
	moved, err := place(t.Context(), f, opened(t, archive))
	if err != nil {
		t.Fatal(err)
	}
	if moved.Digest != original.Digest || moved.Bytes != original.Bytes || moved.Archived != packed.Archived {
		t.Fatalf("moved record: sha256 %s, bytes %d, archived %d; want %s, %d, %d", moved.Digest, moved.Bytes, moved.Archived, original.Digest, original.Bytes, packed.Archived)
	}
	if !moved.First.Equal(original.First) || !moved.Last.Equal(original.Last) {
		t.Fatalf("moved record span %v to %v, want %v to %v", moved.First, moved.Last, original.First, original.Last)
	}
}

// A compressed file whose header lacks the original size or SHA-256 is not
// moved under a record that would name false values.
func TestPlaceRefusesIncompleteHeader(t *testing.T) {
	t.Parallel()
	for name, comment := range map[string]string{
		"no size":   "first=2026-01-01T00:00:00Z last=2026-01-01T00:00:05Z sha256=" + strings.Repeat("a", 64),
		"no digest": "first=2026-01-01T00:00:00Z last=2026-01-01T00:00:05Z bytes=116",
	} {
		t.Run(name, func(t *testing.T) {
			live, archive := t.TempDir(), t.TempDir()
			path := filepath.Join(live, "orders-security-2026-01-01T00-00-00.000.log"+securitylog.PackedSuffix)
			file, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			zw := gzip.NewWriter(file)
			zw.Comment = comment
			_, err = zw.Write([]byte("{}\n"))
			if err := errors.Join(err, zw.Close(), file.Close()); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			f := securitylog.File{Name: filepath.Base(path), Dir: live, Bytes: info.Size(), Packed: true}
			if _, err := place(t.Context(), f, opened(t, archive)); err == nil {
				t.Fatal("a file with an incomplete header was moved")
			}
		})
	}
}

// A folder holds the archive name: place refuses the publication, and no
// temporary file remains beside the held name.
func TestPlaceRemovesTmpOnRenameFailure(t *testing.T) {
	t.Parallel()
	live := t.TempDir()
	archive := t.TempDir()
	src := filepath.Join(live, "orders-security-2026-01-01T00-00-00.000.log")
	if err := os.WriteFile(src, []byte(`{"kind":"request.admitted","time":"2026-01-01T00:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pack(t.Context(), src, live, unboundedArchive); err != nil {
		t.Fatal(err)
	}
	packedName := filepath.Base(src) + securitylog.PackedSuffix
	info, err := os.Stat(filepath.Join(live, packedName))
	if err != nil {
		t.Fatal(err)
	}
	// A folder holds the archive name, so nothing is published there.
	target := filepath.Join(archive, packedName)
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	f := securitylog.File{Name: packedName, Dir: live, Bytes: info.Size(), Packed: true}
	if _, err := place(t.Context(), f, opened(t, archive)); err == nil {
		t.Fatal("place succeeded over a directory target")
	} else if !errors.Is(err, errNameTaken) {
		t.Fatalf("place over a directory target = %v, want errNameTaken", err)
	}
	if left := temporaries(t, target); len(left) != 0 {
		t.Fatalf("orphan temporary files remained beside the held name: %v", left)
	}
}

// A folder created at the archive name while place copies makes the rename
// fail; place removes the temporary copy and no .tmp file remains. An
// attempt counts only when the folder took the name and the rename failed.
func TestPlaceRemovesTmpAfterLateConflict(t *testing.T) {
	t.Parallel()
	for attempt := range 100 {
		live, archive := t.TempDir(), t.TempDir()
		src := filepath.Join(live, "orders-security-2026-01-01T00-00-00.000.log")
		data := make([]byte, 4<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := pack(t.Context(), src, live, unboundedArchive); err != nil {
			t.Fatal(err)
		}
		packedName := filepath.Base(src) + securitylog.PackedSuffix
		target := filepath.Join(archive, packedName)
		placed, held := make(chan struct{}), make(chan struct{})
		taken := false
		go func() {
			defer close(held)
			tick := time.NewTicker(time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-placed:
					return
				case <-tick.C:
					// The pattern is valid, so an error means no match.
					if found, err := filepath.Glob(target + ".*.tmp"); err != nil || len(found) == 0 {
						continue
					}
					// The folder holds the name when the rename runs.
					taken = os.Mkdir(target, 0o700) == nil
					return
				}
			}
		}()
		_, err := place(t.Context(), securitylog.File{Name: packedName, Dir: live, Packed: true}, opened(t, archive))
		close(placed)
		<-held
		if !taken {
			continue
		}
		if _, ok := errors.AsType[*os.LinkError](err); !ok {
			continue
		}
		if left := temporaries(t, target); len(left) != 0 {
			t.Fatalf("attempt %d: temporary files %v remain after place = %v", attempt, left, err)
		}
		return
	}
	t.Fatal("no attempt reached the rename under a folder created during the copy")
}
