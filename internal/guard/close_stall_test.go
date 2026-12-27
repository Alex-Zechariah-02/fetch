// Closing a log whose disk or archiver stalls: close returns within its bound
// and says what is not saved.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestCloseReportsWhatAStalledDiskHolds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), LogFile("orders"))
		stalled := make(chan struct{})
		opened := false
		cfg := logSettings(Storage{})
		cfg.openFile = func(name string, flags int, mode os.FileMode) (*os.File, error) {
			if name == path {
				if opened {
					<-stalled
				}
				opened = true
			}
			return os.OpenFile(name, flags, mode)
		}
		l, err := openLog(t.Context(), path, cfg)
		if err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		// The first record is lost to a failed write, the second waits in the
		// writer for the replacement file, the third in the queue.
		if err := l.file.Close(); err != nil {
			t.Fatal(err)
		}
		l.note(&record{Kind: kindHandled})
		synctest.Wait()
		synctest.Sleep(retryEvery)
		for range 2 {
			l.note(&record{Kind: kindHandled})
			synctest.Wait()
		}
		started := time.Now()
		l.close()
		if took := time.Since(started); took != CloseWait {
			t.Errorf("close took %v, want %v", took, CloseWait)
		}
		var left *stopError
		if !errors.As(l.result(), &left) || left.unsaved != 3 || left.waiting != stepRecords {
			t.Errorf("close reported %v, want 3 records not confirmed saved", l.result())
		}
		if other, ownErr := securitylog.Own(l.path); !errors.Is(ownErr, securitylog.ErrHeld) {
			if other != nil {
				if closeErr := other.Close(); closeErr != nil {
					t.Logf("close competing owner: %v", closeErr)
				}
			}
			t.Errorf("Own while writer stalled = %v, want ErrHeld", ownErr)
		}
		close(stalled)
		<-l.ended
		owner, ownErr := securitylog.Own(l.path)
		if ownErr != nil {
			t.Fatalf("Own after stalled writer finished = %v, want nil", ownErr)
		}
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCloseSavesRecordsBesideAStalledArchiver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l, err := openLog(t.Context(), filepath.Join(dir, LogFile("orders")), logSettings(Storage{}))
		if err != nil {
			t.Fatal(err)
		}
		// An archiver whose pass never ends, as on a mount that hangs.
		l.archive = newArchiver(l, Storage{Archive: filepath.Join(dir, "archive")})
		l.archive.cancel = func() {}
		l.note(&record{Kind: kindHandled})
		started := time.Now()
		l.close()
		if took := time.Since(started); took != CloseWait {
			t.Errorf("close took %v, want %v", took, CloseWait)
		}
		var left *stopError
		if !errors.As(l.result(), &left) || left.waiting != stepArchiver || !left.archiving || left.unsaved != 0 {
			t.Errorf("close reported %v, want the archiver at work and every record saved", l.result())
		}
		// The writer still takes the record that the archiver's deletion waits for.
		if err := l.commitReceipt(t.Context(), record{Kind: kindArchived}); err != nil {
			t.Errorf("a receipt during the stop: %v", err)
		}
		if other, err := securitylog.Own(l.path); !errors.Is(err, securitylog.ErrHeld) {
			if other != nil {
				if closeErr := other.Close(); closeErr != nil {
					t.Logf("close competing owner: %v", closeErr)
				}
			}
			t.Errorf("Own while stalled archiver still running = %v, want ErrHeld", err)
		}
		if saved := count(records(t, dir), kindHandled); saved != 1 {
			t.Errorf("%d records saved, want 1", saved)
		}
		close(l.archive.done)
		<-l.ended
		owner, ownErr := securitylog.Own(l.path)
		if ownErr != nil {
			t.Fatalf("Own after stalled archiver finished = %v, want nil", ownErr)
		}
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
	})
}
