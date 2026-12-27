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
	"strings"
	"testing"
	"time"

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

// pinned is a full log with its archiver and its oldest rotated file, which got
// its copy and its receipt and was opened before its deletion. free lets the
// deletion work.
func pinned(t *testing.T) (r *archiver, first securitylog.File, free func()) {
	t.Helper()
	l, r := fullLog(t)
	files, err := rotatedFiles(t.Context(), l.path, "")
	if err != nil || len(files) == 0 {
		t.Fatalf("the full log's rotated files: %v (%v), want some", files, err)
	}
	if err := r.probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	first = files[0]
	return r, first, undeleted(t, r, first)
}

// undeleted gives f its copy and its receipt, and opens it before its deletion,
// which then fails until free.
func undeleted(t *testing.T, r *archiver, first securitylog.File) (free func()) {
	t.Helper()
	l := r.log
	// The test passes the receipt on to the log's writer.
	defer func() { r.log = l }()
	r.log = &securityLog{path: l.path, limit: l.limit, refuse: l.refuse, evictCh: make(chan entry)}
	done := make(chan error, 1)
	go func() { done <- r.archive(t.Context(), first) }()
	select {
	case receipt := <-r.log.evictCh:
		free = pin(t, first.Path())
		l.evictCh <- receipt
	case err := <-done:
		t.Fatalf("the file got no receipt (%v)", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if p := r.recorded[first.Name]; p == nil || p.state != fileRecorded || p.wait != firstRest {
		t.Fatalf("the file with a failed deletion is remembered as %+v, want it recorded and at rest", p)
	}
	return free
}

// Each pass retries the deletion alone, and a copy that is gone is made again.
func TestUndeletableFileGetsOneReceipt(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]int{"copy in place": 1, "lost copy": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, first, free := pinned(t)
			target := filepath.Join(r.dir, first.Name+securitylog.PackedSuffix)
			if want == 2 {
				remove(t, target)
			}
			r.recorded[first.Name].next = time.Now()
			for range 3 {
				r.pass(t.Context())
			}
			if n := r.receipts(t, first); n != 1 {
				t.Errorf("%d receipts, want 1", n)
			}
			if _, err := os.Stat(first.Path()); err != nil {
				t.Errorf("the original: %v", err)
			}
			free()
			r.pass(t.Context())
			if n := r.receipts(t, first); n != want {
				t.Errorf("%d receipts after the deletion, want %d", n, want)
			}
			if _, err := os.Stat(first.Path()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the original is still there (%v)", err)
			}
			if _, err := os.Stat(target); err != nil {
				t.Errorf("the copy: %v", err)
			}
			waitUntil(t, "admission to resume", func() bool { return admit(r.log, "GET") == nil })
		})
	}
}

// receipts counts the receipts of f in every file of the log but f itself.
func (r *archiver) receipts(t *testing.T, f securitylog.File) (n int) {
	t.Helper()
	files, err := rotatedFiles(t.Context(), r.log.path, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{r.log.path}
	for _, other := range files {
		if other.Plain() != f.Plain() {
			paths = append(paths, other.Path())
		}
	}
	for _, path := range paths {
		for _, e := range fileRecords(t, path) {
			if e.Kind == kindArchived && e.File == f.Plain() {
				n++
			}
		}
	}
	return n
}

// quietly gives the file at path the content that change makes of the present
// one, and keeps its size and time.
func quietly(t *testing.T, path string, change func([]byte)) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(readText(t, path))
	change(data)
	if err := errors.Join(os.WriteFile(path, data, 0o600), os.Chtimes(path, info.ModTime(), info.ModTime())); err != nil {
		t.Fatal(err)
	}
}

// unpack is the content of the compressed file at path, or "" when it is
// missing or damaged.
func unpack(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return ""
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return ""
	}
	return string(data)
}

// The copy or the original changes, with its size and time kept, while the
// original cannot be deleted: what the original holds is never lost.
func TestDeletionNeedsAProvedCopy(t *testing.T) {
	t.Parallel()
	for name, original := range map[string]bool{"copy damaged": false, "original replaced": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, first, free := pinned(t)
			r.recorded[first.Name].next = time.Now()
			packed := first.Name + securitylog.PackedSuffix
			if original {
				free()
				quietly(t, first.Path(), func(data []byte) {
					copy(data, strings.Repeat(" ", len(data)-1)+"\n")
				})
			} else {
				quietly(t, filepath.Join(r.dir, packed), func(data []byte) { data[len(data)*3/4] ^= 0xff })
			}
			want := readText(t, first.Path())
			if !original {
				// While the deletion cannot work, no pass reads the copy, so none finds the damage.
				r.pass(t.Context())
				if n := r.receipts(t, first); n != 1 {
					t.Errorf("%d receipts while the file is held, want 1", n)
				}
				free()
			}
			r.pass(t.Context())
			if _, err := os.Stat(first.Path()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the original is still there after a new copy (%v)", err)
			}
			if unpack(t, filepath.Join(r.dir, packed)) != want && unpack(t, filepath.Join(r.live, packed)) != want {
				t.Error("the original's content is lost")
			}
		})
	}
}

// A compressed file that waits in the log folder moves with its bytes, so the
// bytes prove its copy.
func TestDeletionOfAMovedFileNeedsItsBytes(t *testing.T) {
	t.Parallel()
	for name, damaged := range map[string]bool{"copy whole": false, "copy damaged": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, s := owned(t)
			writeRotation(t, r.live, "orders-security.log.1")
			plain := filepath.Join(r.live, "orders-security.log.1")
			e, err := pack(t.Context(), plain, r.live, unboundedArchive)
			if err != nil {
				t.Fatal(err)
			}
			remove(t, plain)
			f := securitylog.File{Name: filepath.Base(plain) + securitylog.PackedSuffix, Dir: r.live, Bytes: e.Archived, Packed: true}
			free := undeleted(t, r, f)
			r.recorded[f.Name].next = time.Now()
			before := count(fileRecords(t, r.log.path), kindArchived)
			target := filepath.Join(s.Archive, f.Name)
			want := readText(t, target)
			if damaged {
				quietly(t, target, func(data []byte) { data[len(data)*3/4] ^= 0xff })
			}
			free()
			if err := r.archive(t.Context(), f); err != nil {
				t.Fatal(err)
			}
			if got := readText(t, target); got != want {
				t.Error("the archive holds a damaged copy")
			}
			if n := count(fileRecords(t, r.log.path), kindArchived) - before; (n == 1) != damaged {
				t.Errorf("%d more receipts, want one only for a new copy", n)
			}
		})
	}
}

// A file that somebody puts at the name of the recorded one is not deleted
// for the receipt of the other.
func TestReplacedFileKeepsItsContent(t *testing.T) {
	t.Parallel()
	r, first, free := pinned(t)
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
