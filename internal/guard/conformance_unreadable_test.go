// The shared conformance list's unreadable-file scenario: a packed file
// whose bytes are not gzip stays in the archive while the archiver evicts
// the newer packed file over the archive budget in the same pass.

package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// unreadable-file-kept: the archiver keeps a packed file it cannot describe
// and still evicts the newer packed file, whose record is the only one.
func unreadableFileKept(t *testing.T, c conformance) {
	root := t.TempDir()
	dir := filepath.Join(root, "log")
	archive := filepath.Join(root, "archive")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, c.Pack.Name)
	if err := os.WriteFile(src, []byte(c.Pack.Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pack(src, archive, 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	unreadableName := "orders-security-2026-12-19T23-59-59.999.log.gz"
	unreadablePath := filepath.Join(archive, unreadableName)
	if err := os.WriteFile(unreadablePath, []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, c.Active)
	l, err := openLog(t.Context(), path, logSettings(Storage{Archive: archive, ArchiveBytes: 1, MinFree: 1}))
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	gz := filepath.Join(archive, c.Pack.Name+packedSuffix)
	waitUntil(t, "the packed file to be evicted", func() bool {
		_, err := os.Stat(gz)
		return errors.Is(err, fs.ErrNotExist)
	})
	l.close()
	if _, err := os.Stat(unreadablePath); err != nil {
		t.Fatalf("unreadable file lost: %v", err)
	}
	var evicted []record
	for _, r := range records(t, dir) {
		if r.Kind == kindEvicted {
			evicted = append(evicted, r)
		}
	}
	if len(evicted) != 1 || evicted[0].File != c.Pack.Name {
		t.Fatalf("%d log.evicted records %v, want exactly one naming %q", len(evicted), evicted, c.Pack.Name)
	}
}
