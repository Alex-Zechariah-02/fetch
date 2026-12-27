// The restart-at-eviction scenario of the shared conformance list: a
// withdrawn eviction record is never written, and the restarted log still
// evicts the file under the archive budget.

package guard

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
	"github.com/Alex-Zechariah-02/apiward/securitylog/securitylogtest"
)

// restart-at-eviction: an eviction record whose wait ends is withdrawn — it
// is never written and its file stays; after a restart the archiver evicts
// the file under its budget with exactly one record naming it.
func restartAtEviction(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "archive")
	if err := os.Mkdir(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, securitylogtest.Packed().Name)
	if err := os.WriteFile(src, []byte(securitylogtest.Packed().Content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := pack(t.Context(), src, archive, 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, securitylogtest.Active)
	l := newLog(path, logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), slowSave/2)
	defer cancel()
	err := l.commitEviction(ctx, &record{Kind: kindEvicted, File: securitylogtest.Packed().Name}, 0)
	if !errors.Is(err, errLogTimeout) {
		t.Fatalf("eviction wait: %v, want timeout", err)
	}
	go l.run()
	if err := admit(l, "GET"); err != nil {
		t.Error(err)
	}
	// Let the writer consume the withdrawn entry before the queue closes.
	waitUntil(t, "the eviction slot to empty", func() bool { return len(l.evictCh) == 0 })
	l.close()
	gz := filepath.Join(archive, securitylogtest.Packed().Name+securitylog.PackedSuffix)
	if _, err := os.Stat(gz); err != nil {
		t.Fatalf("packed file lost while its record was withdrawn: %v", err)
	}
	if n := count(records(t, dir), kindEvicted); n != 0 {
		t.Fatalf("%d log.evicted records, want none", n)
	}
	l, err = openLog(t.Context(), path, logSettings(Storage{Archive: archive, ArchiveBytes: 1, MinFree: 1}))
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the packed file to be evicted", func() bool {
		_, err := os.Stat(gz)
		return errors.Is(err, fs.ErrNotExist)
	})
	l.close()
	var evicted []record
	for _, r := range records(t, dir) {
		if r.Kind == kindEvicted {
			evicted = append(evicted, r)
		}
	}
	if len(evicted) != 1 || evicted[0].File != securitylogtest.Packed().Name {
		t.Fatalf("%d log.evicted records %v, want exactly one naming %q", len(evicted), evicted, securitylogtest.Packed().Name)
	}
}
