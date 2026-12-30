// The stop of a log that is not open yet, its readers meanwhile, and the end of an
// outage without a request.

package guard

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// The control listener and the stop read a log whose attempt still runs. An archiver
// that started after the stop had begun would have nobody to end it. On the real
// clock, as the next test: a worker left behind would keep a fake one running.
func TestReadersBeforeTheOpening(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	entered, held := make(chan struct{}), make(chan struct{})
	first := true
	cfg := logSettings(Storage{Archive: filepath.Join(dir, "archive"), MinFree: 1})
	cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if first {
			first = false
			return nil, errors.New("test: open failed")
		}
		close(entered)
		<-held
		return os.OpenFile(name, flag, perm)
	}
	l := openTest(t, filepath.Join(dir, LogFile("orders")), cfg, false)
	g := &Guard{api: "orders", log: l, limiter: newLimiter()}
	g.blocked.Store(&map[string]bool{})
	l.note(&record{Kind: kindHandled})
	read := func() {
		w := httptest.NewRecorder()
		g.Status(w, httptest.NewRequest(http.MethodGet, "/guard", nil))
		var answer map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
			t.Error(err)
		}
		if _, archive := answer["log_archive_ok"]; archive || answer["log_failed"] != true || answer["log_bytes"] != 0.0 {
			t.Errorf("the status before the log is open: %v", answer)
		}
	}
	for waiting := true; waiting; {
		read()
		select {
		case <-entered:
			waiting = false
		default:
			runtime.Gosched()
		}
	}
	closed := make(chan error, 1)
	go func() { closed <- g.Close() }()
	var left *stopError
	waitUntil(t, "the stop to wait for the writer", func() bool {
		return errors.As(l.result(), &left) && left.waiting == stepRecords
	})
	read()
	if left.archiving || left.unsaved != 1 || left.cause == nil {
		t.Errorf("the stop during an attempt: %v, want one record and the cause of the attempt before", left)
	}
	close(held)
	if err := <-closed; err != nil {
		t.Error(err)
	}
	if n := count(records(t, dir), kindHandled); n != 1 {
		t.Errorf("%d records saved, want 1", n)
	}
}

func TestStopOfAnUnopenedLogCountsOnce(t *testing.T) {
	t.Parallel()
	l := openTest(t, filepath.Join(t.TempDir(), "log", LogFile("orders")), logSettings(Storage{}), false)
	for range 3 {
		l.note(&record{Kind: kindRejected})
	}
	l.close()
	var end *stopError
	if err := l.result(); !errors.As(err, &end) || !end.ended || end.late || end.unsaved != 3 || len(end.refused) != 0 || !errors.Is(end.cause, fs.ErrNotExist) {
		t.Errorf("the stop: %v, want 3 records not saved and the missing folder", err)
	}
}

// The folder comes back just before the stop, whose context has ended already.
func TestStopSavesTheQueueOfALogThatCanOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "log")
		path := filepath.Join(dir, LogFile("orders"))
		ctx, cancel := context.WithCancel(t.Context())
		l, err := openLog(ctx, path, logSettings(Storage{}))
		if err != nil {
			t.Fatal(err)
		}
		l.note(&record{Kind: kindHandled})
		makeFolder(t, dir)
		if err := os.WriteFile(path, appendRecord(nil, &record{Seq: 1, Kind: kindAdmitted}), 0o600); err != nil {
			t.Fatal(err)
		}
		cancel()
		l.close()
		if err := l.result(); err != nil {
			t.Error(err)
		}
		if got, want := kindsOf(records(t, dir)), []kind{kindAdmitted, kindHandled}; !slices.Equal(got, want) {
			t.Errorf("the log holds %v, want %v", got, want)
		}
	})
}

func TestIdleLogRecovers(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(l *securityLog){
		"down":     func(l *securityLog) { l.recordFailure(syncError{fs.ErrInvalid}) },
		"no space": func(l *securityLog) { l.recordFailure(fullDisk()) },
		"full":     func(l *securityLog) { l.recordFailure(errFolderFull) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				l := openTest(t, filepath.Join(t.TempDir(), LogFile("orders")), logSettings(Storage{Refuse: true}), true)
				defer l.close()
				synctest.Sleep(retryEvery / 4)
				fail(l)
				synctest.Sleep(retryEvery - 1)
				if !l.unavailable() {
					t.Error("the log recovered before its pause ended")
				}
				synctest.Sleep(1)
				if l.unavailable() {
					t.Errorf("state %d a second after the failure, want a log that writes", l.currentHealth())
				}
			})
		})
	}
}

func TestUnavailableLogRefusesAtOnce(t *testing.T) {
	t.Parallel()
	for _, state := range []logHealth{healthOpening, healthConflict, healthFailed, healthFull, healthDown, healthNoSpace} {
		synctest.Test(t, func(t *testing.T) {
			l := idleLog(t)
			l.health.Store(int32(state))
			started := time.Now()
			err := l.commit(t.Context(), &record{Kind: kindBlocked})
			if took := time.Since(started); took >= 100*time.Millisecond || !errors.Is(err, errLogFailed) || errors.Is(err, errLogTimeout) {
				t.Errorf("state %d: a commit ended after %v with %v, want a refusal at once", state, took, err)
			}
			if l.refused[kindBlocked] != 1 || len(l.queue) != 0 {
				t.Errorf("state %d: %d refused records counted, %d queued, want 1 and 0", state, l.refused[kindBlocked], len(l.queue))
			}
		})
	}
}
