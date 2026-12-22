// Closing a log while its archiver evicts: close stops the archiver first,
// so each deleted file has its record.

package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestCloseFinishesAnEviction(t *testing.T) {
	t.Parallel()
	l, dir := archived(t, small(Storage{ArchiveBytes: 1}))
	for range 12 {
		if err := admit(l, strings.Repeat("M", 4096)); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "the first eviction", func() bool { return l.archive.evictions.Load() > 0 })
	l.close()
	if l.closeError != nil {
		t.Fatal(l.closeError)
	}
	rs := records(t, dir)
	recorded := map[string]bool{}
	for _, r := range rs {
		if r.Kind == kindEvicted {
			recorded[r.File] = true
		}
	}
	if int64(len(recorded)) != l.archive.evictions.Load() {
		t.Errorf("%d files recorded as evicted, %d evicted", len(recorded), l.archive.evictions.Load())
	}
	for name := range recorded {
		for _, folder := range []string{dir, filepath.Join(dir, "archive")} {
			if _, err := os.Stat(filepath.Join(folder, name+securitylog.PackedSuffix)); err == nil {
				t.Errorf("%s has an eviction record and is still in %s", name, folder)
			}
		}
	}
}
