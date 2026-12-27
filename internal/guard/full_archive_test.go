// A log that refuses records because its folder is full, and an archive that can
// take the rotated files again.

package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// fullLog is a log in refuse mode that took records until its folder was full,
// with no archiver at work, and the archiver that a test drives.
func fullLog(t *testing.T) (*securityLog, *archiver) {
	t.Helper()
	dir := t.TempDir()
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), small(Storage{Refuse: true}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	for admit(l, "GET") == nil {
	}
	if state := l.currentHealth(); state != healthFull {
		t.Fatalf("the filled log is in state %d, want %d", state, healthFull)
	}
	return l, newArchiver(l, Storage{Archive: filepath.Join(dir, "archive"), Refuse: true, MinFree: 1})
}

// The receipts pass the size bound by a fixed room at most, and admission stays
// refused meanwhile.
func TestFullLogTakesReceiptsWithinTheirRoom(t *testing.T) {
	t.Parallel()
	l, _ := fullLog(t)
	taken := 0
	var err error
	for ; err == nil && taken <= receiptRoom; taken++ {
		err = l.commitReceipt(t.Context(), record{Kind: kindArchived, File: "orders-security.log.1", Target: targetArchive})
		if admit(l, "GET") == nil {
			t.Fatalf("a request was admitted beside receipt %d", taken)
		}
	}
	if !errors.Is(err, errFolderFull) || taken < 2 {
		t.Errorf("after %d receipts: %v, want several and then %v", taken, err, errFolderFull)
	}
	if size, limit := l.written.Load(), overrun*l.limit+receiptRoom; size <= overrun*l.limit || size > limit {
		t.Errorf("the active file holds %d bytes, want over %d and at most %d", size, overrun*l.limit, limit)
	}
}

func TestFullLogResumesOnceTheArchiveTakesFiles(t *testing.T) {
	t.Parallel()
	l, r := fullLog(t)
	waiting, err := rotatedFiles(t.Context(), l.path, "")
	if err != nil || len(waiting) == 0 {
		t.Fatalf("the full log's rotated files: %v (%v), want some", waiting, err)
	}
	r.pass(t.Context())
	// The receipts themselves may have filled another file meanwhile.
	for _, f := range waiting {
		if _, err := os.Stat(f.Path()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still in the log folder (%v)", f.Name, err)
		}
	}
	waitUntil(t, "admission to resume", func() bool { return admit(l, "GET") == nil })
}
