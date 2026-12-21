// Tests for reading packed guard archive metadata headers.

package guard

import (
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// stored rejects a compressed archive whose header carries malformed times.
func TestStoredRefusesBadHeaderTimes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	name := "orders-security-2026-01-01T00-00-00.000.log.gz"
	path := filepath.Join(dir, name)
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(out)
	zw.Comment = "first=not-a-time last=still-bad sha256=abc bytes=1"
	if _, err := zw.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(zw.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stored(securitylog.File{Name: name, Dir: dir, Bytes: info.Size(), Packed: true}); err == nil {
		t.Fatal("stored accepted malformed header timestamps")
	}
}

// header refuses an archive whose header names a negative original size.
func TestHeaderRefusesNegativeSize(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "orders-security-2026-01-01T00-00-00.000.log.gz")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := gzip.NewWriter(out)
	zw.Comment = "first=2026-01-01T00:00:00Z last=2026-01-01T00:00:01Z sha256=abc bytes=-1"
	if _, err := zw.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(zw.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	if r, err := header(path); err == nil {
		t.Fatalf("header accepted a negative original size: %d", r.Bytes)
	}
}
