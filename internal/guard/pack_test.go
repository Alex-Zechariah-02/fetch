// Tests for reading packed guard archive metadata headers.

package guard

import (
	"compress/gzip"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// commented writes a packed file with this gzip header comment and returns
// its path.
func commented(t *testing.T, comment string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "orders-security-2026-01-01T00-00-00.000.log.gz")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(out)
	zw.Comment = comment
	if _, err := zw.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(zw.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

// stored rejects a compressed archive whose header carries malformed times.
func TestStoredRefusesBadHeaderTimes(t *testing.T) {
	t.Parallel()
	path := commented(t, "first=not-a-time last=still-bad sha256=abc bytes=1")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stored(t.Context(), opened(t, filepath.Dir(path)), securitylog.File{Name: filepath.Base(path), Dir: filepath.Dir(path), Bytes: info.Size(), Packed: true}); err == nil {
		t.Fatal("stored accepted malformed header timestamps")
	}
}

// header sets no limit of its own: it reads the largest size a header can name.
func TestHeaderReadsLargestSize(t *testing.T) {
	t.Parallel()
	const largest int64 = math.MaxInt64
	path := commented(t, fmt.Sprintf("first=2026-01-01T00:00:00Z last=2026-01-01T00:00:01Z sha256=abc bytes=%d", largest))
	if r, err := header(path); err != nil || r.Bytes != largest {
		t.Fatalf("header read size %d, error %v; want %d", r.Bytes, err, largest)
	}
}

// header refuses an archive whose header names a negative original size.
func TestHeaderRefusesNegativeSize(t *testing.T) {
	t.Parallel()
	path := commented(t, "first=2026-01-01T00:00:00Z last=2026-01-01T00:00:01Z sha256=abc bytes=-1")
	if r, err := header(path); err == nil {
		t.Fatalf("header accepted a negative original size: %d", r.Bytes)
	}
}
