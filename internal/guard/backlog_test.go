// Backlog and archive figures while an interrupted move leaves two packed copies.

package guard

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestMeasureCountsPackedBacklogAndArchivedBytes(t *testing.T) {
	t.Parallel()
	live, archive := t.TempDir(), t.TempDir()
	plain := "orders-security.log.1"
	name := plain + securitylog.PackedSuffix
	writeRotation(t, live, plain)
	src := filepath.Join(live, plain)
	for _, dir := range []string{live, archive} {
		if _, err := pack(t.Context(), src, dir, unboundedArchive); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(archive, name))
	if err != nil {
		t.Fatal(err)
	}
	cfg := logSettings(Storage{Archive: archive, Refuse: true, ArchiveBytes: info.Size() - 1})
	l := newLog(filepath.Join(live, LogFile("orders")), cfg)
	r := newArchiver(l, cfg.storage)
	if err := r.measureArchive(); err != nil {
		t.Fatal(err)
	}
	if err := r.measure(securitylog.DiskOf); err != nil {
		t.Fatal(err)
	}
	if got := r.waiting.Load(); got != 1 {
		t.Errorf("pending files = %d, want 1 packed file still in live", got)
	}
	if got := r.stored.Load(); got != info.Size() {
		t.Errorf("archive bytes = %d, want %d while both copies exist", got, info.Size())
	}
}
