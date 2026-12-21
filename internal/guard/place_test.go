// Moving a compressed file into the archive records the original file's
// size and SHA-256 from its header, as compressing it does.

package guard

import (
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	original, err := describe(src)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := pack(src, live, unboundedArchive)
	if err != nil {
		t.Fatal(err)
	}
	f := securitylog.File{Name: filepath.Base(src) + securitylog.PackedSuffix, Dir: live, Bytes: packed.Archived, Packed: true}
	moved, err := place(f, archive)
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
			if _, err := place(f, archive); err == nil {
				t.Fatal("a file with an incomplete header was moved")
			}
		})
	}
}
