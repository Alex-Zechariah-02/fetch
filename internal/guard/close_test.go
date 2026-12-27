// Closing a log while its archiver evicts: close stops the archiver first,
// so each deleted file has its record.

package guard

import (
	"cmp"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// Twenty logs close at staggered times just after their archive takes the
// rotated file, while its eviction runs; each rotated file is gone exactly when one log.evicted names it.
func TestCloseFinishesAnEviction(t *testing.T) {
	t.Parallel()
	for i := range 20 {
		l, dir := archived(t, small(Storage{ArchiveBytes: 1}))
		for range 12 {
			if err := admit(l, strings.Repeat("M", 4096)); err != nil {
				t.Fatalf("log %d: %v", i, err)
			}
			if l.written.turns.Load() != 0 {
				break
			}
		}
		if l.written.turns.Load() == 0 {
			t.Fatalf("log %d: no rotation after 12 admissions", i)
		}
		if i == 19 {
			waitUntil(t, "the first eviction", func() bool { return l.archive.evictions.Load() > 0 })
		} else {
			// The eviction follows as soon as the archive holds the file.
			for start := time.Now(); l.archive.stored.Load() == 0 && l.archive.evictions.Load() == 0; runtime.Gosched() {
				if time.Since(start) > 10*time.Second {
					t.Fatalf("log %d: the rotated file never reached the archive", i)
				}
			}
			// A timer is too coarse for this window on Windows.
			for start := time.Now(); time.Since(start) < time.Duration(i)*100*time.Microsecond; {
				runtime.Gosched()
			}
		}
		l.close()
		if err := l.result(); err != nil {
			t.Fatalf("log %d: %v", i, err)
		}
		rs := records(t, dir)
		// A stop after the copy and before its receipt leaves a rotated file in both
		// folders, so a record can be read twice, the same in every field.
		slices.SortStableFunc(rs, func(a, b record) int { return cmp.Compare(a.Seq, b.Seq) })
		rs = slices.CompactFunc(rs, func(a, b record) bool { return reflect.DeepEqual(a, b) })
		names := map[string]bool{}
		for _, r := range rs {
			if r.Kind == kindArchived || r.Kind == kindEvicted {
				names[r.File] = true
			}
		}
		rotated, err := rotatedFiles(t.Context(), l.path, filepath.Join(dir, "archive"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range rotated {
			names[f.Plain()] = true
		}
		if len(names) == 0 {
			t.Fatalf("log %d: rotation left no rotated file and no record", i)
		}
		for name := range names {
			var evicted int
			for _, r := range rs {
				if r.Kind == kindEvicted && r.File == name {
					evicted++
				}
			}
			var present bool
			for _, path := range []string{
				filepath.Join(dir, name),
				filepath.Join(dir, name+securitylog.PackedSuffix),
				filepath.Join(dir, "archive", name+securitylog.PackedSuffix),
			} {
				if _, err := os.Stat(path); err == nil {
					present = true
				}
			}
			switch {
			case evicted > 1:
				t.Errorf("log %d: %d eviction records name %s", i, evicted, name)
			case evicted == 1 && present:
				t.Errorf("log %d: evicted %s remains in a folder", i, name)
			case evicted == 0 && !present:
				t.Errorf("log %d: %s is gone without an eviction record", i, name)
			}
		}
	}
}
