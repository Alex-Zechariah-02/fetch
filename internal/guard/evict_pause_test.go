// An eviction that is due while the log cannot write: the archiver tries it once
// a pass, and the recovery wakes it for the file that was replaced.

package guard

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestEvictionOfADownLogWaitsForThePass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// The writer opens the file once a second, and a pass once more; past this many
		// one of them runs without a pause.
		const most = int32(archiveCheck/retryEvery) + 1
		var broken atomic.Bool
		var opens atomic.Int32
		cfg := small(Storage{ArchiveBytes: 1 << 30})
		cfg.openFile = func(name string, flags int, mode os.FileMode) (*os.File, error) {
			file, err := os.OpenFile(name, flags, mode)
			if err != nil || filepath.Ext(name) != ".log" || !broken.Load() {
				return file, err
			}
			if opens.Add(1) > most {
				<-time.After(time.Hour) // lets the test end
			}
			// A file that opens and takes no write.
			if err := file.Close(); err != nil {
				return nil, err
			}
			return os.Open(name)
		}
		l, dir := archived(t, cfg)
		defer l.close()
		// Enough to fill several files.
		for range 12 {
			if err := admit(l, strings.Repeat("M", 1024)); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		l.archive.budget = 1 // an eviction is due at the next pass
		broken.Store(true)
		if err := l.file.Close(); err != nil {
			t.Fatal(err)
		}
		if admit(l, "GET") == nil {
			t.Fatal("a request was admitted without its record")
		}
		synctest.Sleep(archiveCheck)
		if n := opens.Load(); n == 0 || n > most {
			t.Fatalf("the log opened its file %d times in one pass, want 1 to %d", n, most)
		}
		broken.Store(false)
		// With the bound of one byte each eviction record would need the next eviction.
		l.archive.budget = cfg.storage.ArchiveBytes
		l.archive.signal() // hands the bound over; the log still takes no receipt
		synctest.Sleep(retryEvery)
		if err := admit(l, "GET"); err != nil {
			t.Fatalf("the log did not recover: %v", err)
		}
		synctest.Wait()
		waiting, err := rotatedFiles(t.Context(), filepath.Join(dir, "orders-security.log"), "")
		if err != nil {
			t.Fatal(err)
		}
		if len(waiting) != 0 {
			t.Fatalf("%d files wait after the recovery, want none", len(waiting))
		}
	})
}
