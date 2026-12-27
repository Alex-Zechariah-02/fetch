// A file that a pass cannot finish holds back no other file, and a damaged
// original never replaces the copy that the archive holds.

package guard

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestRestGrowsToItsLimit(t *testing.T) {
	t.Parallel()
	var p recorded
	for want := firstRest; want < longRest; want *= 2 {
		if p.rest(); p.wait != want || time.Until(p.next) > want {
			t.Fatalf("the file rests %v until %v, want %v", p.wait, p.next, want)
		}
	}
	for range 2 {
		if p.rest(); p.wait != longRest {
			t.Errorf("the file rests %v, want at most %v", p.wait, longRest)
		}
	}
}

func TestUndeletableFileHoldsBackNoOther(t *testing.T) {
	t.Parallel()
	r, _ := owned(t)
	held, next := securitylog.File{Name: "orders-security-2026-01-01T00-00-00.000.log", Dir: r.live}, securitylog.File{Name: "orders-security-2026-01-02T00-00-00.000.log", Dir: r.live}
	writeRotation(t, r.live, held.Name)
	writeRotation(t, r.live, next.Name)
	free := pin(t, held.Path())
	r.pass(t.Context())
	// Elsewhere the folder's mode holds every file.
	if _, err := os.Stat(next.Path()); runtime.GOOS == "windows" && (!os.IsNotExist(err) || r.receipts(t, next) != 1) {
		t.Errorf("the file after the held one is not archived (%v)", err)
	}
	free()
	r.pass(t.Context())
	for _, f := range []securitylog.File{held, next} {
		if _, err := os.Stat(f.Path()); !os.IsNotExist(err) {
			t.Errorf("the original %s is still there (%v)", f.Name, err)
		}
	}
	if len(r.recorded) != 0 {
		t.Errorf("%d files are still remembered, want none", len(r.recorded))
	}
}

// A deletion that failed after its proof is not proved again at each pass.
func TestFailedDeletionWaitsForItsNextProof(t *testing.T) {
	t.Parallel()
	r, first, free := pinned(t)
	free()
	r.pass(t.Context())
	if _, err := os.Stat(first.Path()); err != nil {
		t.Errorf("the pass after a failed deletion proved the copy again (%v)", err)
	}
	r.recorded[first.Name].next = time.Now()
	r.pass(t.Context())
	if _, err := os.Stat(first.Path()); !os.IsNotExist(err) {
		t.Errorf("the original is still there after its rest (%v)", err)
	}
}

// The archive is away and the compressed file beside the original is damaged:
// the original stays, and the files after it are compressed.
func TestDamagedLiveCopyHoldsBackNoOther(t *testing.T) {
	t.Parallel()
	r, s := owned(t)
	unplug(t, s.Archive)
	first, second := filepath.Join(r.live, "orders-security-2026-01-01T00-00-00.000.log"), filepath.Join(r.live, "orders-security-2026-01-02T00-00-00.000.log")
	writeRotation(t, r.live, filepath.Base(first))
	writeRotation(t, r.live, filepath.Base(second))
	damaged := first + securitylog.PackedSuffix
	plantFile(t, damaged, "no gzip")
	r.pass(t.Context())
	if _, err := os.Stat(first); err != nil {
		t.Errorf("the original beside the damaged file: %v", err)
	}
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Errorf("the second original is still there (%v)", err)
	}
	if _, err := os.Stat(second + securitylog.PackedSuffix); err != nil {
		t.Errorf("the second file's copy: %v", err)
	}
	if got := readText(t, damaged); got != "no gzip" {
		t.Errorf("the damaged file holds %q, want it unchanged", got)
	}
}

// A file that was compressed in the log folder moved and could not be deleted;
// then its payload was damaged, with its size and time kept.
func TestDamagedOriginalKeepsTheCopy(t *testing.T) {
	t.Parallel()
	for name, restart := range map[string]bool{"same run": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, s := owned(t)
			plain := securitylog.File{Name: "orders-security.log.1", Dir: r.live}
			writeRotation(t, r.live, plain.Name)
			if _, err := pack(t.Context(), plain.Path(), r.live, unboundedArchive); err != nil {
				t.Fatal(err)
			}
			remove(t, plain.Path())
			original, target := plain.Path()+securitylog.PackedSuffix, filepath.Join(s.Archive, plain.Name+securitylog.PackedSuffix)
			f := securitylog.File{Name: filepath.Base(original), Dir: r.live, Packed: true}
			info, err := os.Stat(original)
			if err != nil {
				t.Fatal(err)
			}
			f.Bytes = info.Size()
			free := undeleted(t, r, f)
			r.recorded[f.Name].next = time.Now()
			whole := readText(t, target)
			free()
			quietly(t, original, func(data []byte) { data[len(data)*3/4] ^= 0xff })
			damaged := readText(t, original)
			if restart {
				clear(r.recorded)
			}
			for range 2 {
				r.pass(t.Context())
			}
			if readText(t, target) != whole {
				t.Error("the archive holds the damaged file")
			}
			if readText(t, original) != damaged {
				t.Error("the damaged original changed")
			}
			if n := r.receipts(t, plain); n != 1 {
				t.Errorf("%d receipts, want 1", n)
			}
		})
	}
}

// The file changes between its proof and its deletion.
func TestDeletionLooksAtTheFileLast(t *testing.T) {
	t.Parallel()
	r, first, free := pinned(t)
	free()
	plantFile(t, first.Path(), "{}\n")
	if err := r.release(first, r.recorded[first.Name]); err == nil {
		t.Error("the changed file was released")
	}
	if got := readText(t, first.Path()); got != "{}\n" {
		t.Errorf("the file holds %q, want its new content", got)
	}
}
