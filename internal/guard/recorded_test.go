// A full log whose oldest rotated file cannot be deleted.

package guard

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// pin keeps the file at path from being deleted until the function it returns.
func pin(t *testing.T, path string) (free func()) {
	t.Helper()
	if runtime.GOOS == "windows" {
		// os.Open does not share deletion.
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		}
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder's mode bits")
	}
	mode := func(mode os.FileMode) {
		if err := os.Chmod(filepath.Dir(path), mode); err != nil {
			t.Error(err)
		}
	}
	mode(0o500)
	t.Cleanup(func() { mode(0o700) })
	return func() { mode(0o700) }
}

// Each pass retries the deletion alone, and a copy that is gone is made again.
func TestUndeletableFileGetsOneReceipt(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]int{"copy in place": 1, "lost copy": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, r := fullLog(t)
			files, err := rotatedFiles(l.path, "")
			if err != nil || len(files) == 0 {
				t.Fatalf("the full log's rotated files: %v (%v), want some", files, err)
			}
			if err := r.probe(); err != nil {
				t.Fatal(err)
			}
			first := files[0]
			free := pin(t, first.Path())
			for range 3 {
				r.pass(t.Context())
			}
			target := filepath.Join(r.dir, first.Name+securitylog.PackedSuffix)
			if want == 2 {
				remove(t, target)
				r.pass(t.Context())
			}
			if n := count(fileRecords(t, l.path), kindArchived); n != want {
				t.Errorf("%d receipts, want %d", n, want)
			}
			if _, err := os.Stat(first.Path()); err != nil {
				t.Errorf("the original: %v", err)
			}
			free()
			r.pass(t.Context())
			if _, err := os.Stat(first.Path()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the original is still there (%v)", err)
			}
			if _, err := os.Stat(target); err != nil {
				t.Errorf("the copy: %v", err)
			}
			waitUntil(t, "admission to resume", func() bool { return admit(l, "GET") == nil })
		})
	}
}

// A file that somebody puts at the name of the recorded one is not deleted
// for the receipt of the other.
func TestReplacedFileKeepsItsContent(t *testing.T) {
	t.Parallel()
	l, r := fullLog(t)
	files, err := rotatedFiles(l.path, "")
	if err != nil || len(files) == 0 {
		t.Fatalf("the full log's rotated files: %v (%v), want some", files, err)
	}
	if err := r.probe(); err != nil {
		t.Fatal(err)
	}
	first := files[0]
	free := pin(t, first.Path())
	r.pass(t.Context())
	free()
	const other = "{}\n"
	if err := os.WriteFile(first.Path(), []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	r.pass(t.Context())
	// The archive holds the recorded file under that name, so this one stays in the log folder, compressed.
	packed, err := os.ReadFile(first.Path() + securitylog.PackedSuffix)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(reader); err != nil || string(data) != other {
		t.Errorf("the other file reads %q (%v), want it kept", data, err)
	}
}
