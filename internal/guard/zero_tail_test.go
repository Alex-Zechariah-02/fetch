// A replaced log file keeps the zero tail of its last fill. Its archived
// copy and the description of that copy hold the records only.

package guard

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// unpacked reads the content of the packed file at path.
func unpacked(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	data, err := io.ReadAll(zr)
	if err := errors.Join(err, zr.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestPackStopsAtLastRecord(t *testing.T) {
	t.Parallel()
	live, archive := t.TempDir(), t.TempDir()
	src := filepath.Join(live, "orders-security-2026-01-01T00-00-00.000.log")
	line := `{"kind":"request.admitted","time":"2026-01-01T00:00:00Z"}` + "\n"
	if err := os.WriteFile(src, append([]byte(line), make([]byte, 4096)...), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := pack(t.Context(), src, archive, unboundedArchive)
	if err != nil {
		t.Fatal(err)
	}
	if got := unpacked(t, filepath.Join(archive, filepath.Base(src)+securitylog.PackedSuffix)); got != line {
		t.Errorf("archived content has %d bytes, want the %d of the record", len(got), len(line))
	}
	sum := sha256.Sum256([]byte(line))
	if r.Bytes != int64(len(line)) || r.Digest != hex.EncodeToString(sum[:]) {
		t.Errorf("described %d bytes, sha256 %s; want those of the record", r.Bytes, r.Digest)
	}
}

// The packer finds the record times in the text that the encoder writes.
func TestPackedTimesFollowRecords(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := admit(l, "GET"); err != nil {
			t.Fatal(err)
		}
	}
	l.close()
	written := records(t, dir)
	if len(written) != 3 {
		t.Fatalf("%d records written, want 3", len(written))
	}
	src := filepath.Join(dir, "orders-security-2026-01-01T00-00-00.000.log")
	if err := os.Rename(l.path, src); err != nil {
		t.Fatal(err)
	}
	archive := t.TempDir()
	if _, err := pack(t.Context(), src, archive, unboundedArchive); err != nil {
		t.Fatal(err)
	}
	h, err := header(filepath.Join(archive, filepath.Base(src)+securitylog.PackedSuffix))
	if err != nil {
		t.Fatal(err)
	}
	if !h.First.Equal(written[0].Time) || !h.Last.Equal(written[2].Time) || h.First.Equal(time.Time{}) {
		t.Fatalf("header names %v to %v, want %v to %v", h.First, h.Last, written[0].Time, written[2].Time)
	}
}
