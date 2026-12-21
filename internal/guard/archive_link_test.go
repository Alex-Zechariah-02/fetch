//go:build !windows

// An archive folder spelled through a link's parent resolves to a different
// folder than a joined path cleans to: the compressed file must reach the
// folder os.Stat names, not the log folder a lexical join lands in.

package guard

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// An archive set to <live>/link/.. where link points at a folder's child is
// the child folder's parent, not the log folder filepath.Join cleans to:
// one pass must leave the compressed file in that parent with the rotation's
// content, not replace and delete the copy in the log folder.
func TestArchiveLinkParentKeepsRotatedFile(t *testing.T) {
	t.Parallel()
	live := t.TempDir()
	path := filepath.Join(live, "orders-security.log")
	cfg := logSettings(Storage{})
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	writeRotation(t, live, "orders-security.log.1")
	want, err := os.ReadFile(filepath.Join(live, "orders-security.log.1"))
	if err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	child := filepath.Join(other, "child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(child, filepath.Join(live, "link")); err != nil {
		t.Fatal(err)
	}
	s := cfg.storage
	s.Archive = filepath.Join(live, "link") + string(filepath.Separator) + ".."
	r := newArchiver(l, s, cfg.pause)
	r.pass(t.Context())
	file, err := os.Open(filepath.Join(other, "orders-security.log.1"+securitylog.PackedSuffix))
	if err != nil {
		t.Fatalf("rotated file not compressed into the resolved archive folder: %v", err)
	}
	zr, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("compressed file's content differs from the rotation's")
	}
}
