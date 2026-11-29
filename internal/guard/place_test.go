// Moving a compressed file into the archive records the original file's
// size and SHA-256 from its header, as compressing it does.

package guard

import (
	"os"
	"path/filepath"
	"testing"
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
	packed, err := pack(src, live)
	if err != nil {
		t.Fatal(err)
	}
	f := logFile{name: filepath.Base(src) + packedSuffix, dir: live, bytes: packed.Archived, packed: true}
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
