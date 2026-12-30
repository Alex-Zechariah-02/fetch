// What a stop says of records that the log refused or lost: a record that was owed
// makes the stop incomplete, also when every worker ended in time.

package guard

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// Nobody has a right to a record once the last producer has left: it is refused, and
// the stop names it although every worker ended in time.
func TestStopNamesARecordAfterTheLastProducer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l, err := openLog(t.Context(), filepath.Join(dir, LogFile("orders")), logSettings(Storage{}))
		if err != nil {
			t.Fatal(err)
		}
		// The archiver holds the stop between its last producer and its end.
		l.archive = newArchiver(l, Storage{Archive: filepath.Join(dir, "archive")})
		l.archive.cancel = func() {}
		go l.close()
		synctest.Wait()
		l.note(&record{Kind: kindHandled})
		l.note(&record{Kind: kindHandled})
		if err := l.commit(t.Context(), &record{Kind: kindAdmitted}); err == nil {
			t.Error("an admission after the last producer was taken")
		}
		close(l.archive.done)
		<-l.ended
		var end *stopError
		if !errors.As(l.result(), &end) || end.late || end.refused[kindHandled] != 2 || end.refused[kindAdmitted] != 1 {
			t.Errorf("the final result is %v, want 2 outcomes and 1 admission refused", l.result())
		}
		if n := count(records(t, dir), kindHandled); n != 0 {
			t.Errorf("%d of the refused records are in the log", n)
		}
	})
}

// A lost record makes the stop incomplete unless the loss count answers for it, which
// it does only for a refusal without an admission.
func TestStopNamesEachOwedRecordThatWasLost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		lost     kind
		admitted bool
		owed     bool
	}{
		"outcome":                      {kindHandled, false, true},
		"blocked list":                 {kindBlocked, false, true},
		"refusal after an admission":   {kindRejected, true, true},
		"refusal without an admission": {kindRejected, false, false},
		"refused admission":            {kindAdmitted, false, false},
		"summary of refusals":          {kindSummary, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			broken := make(chan struct{}, 1)
			cfg := logSettings(Storage{})
			cfg.syncFile = func(file *os.File) error {
				select {
				case <-broken:
					return errors.New("sync failed")
				default:
					return syncActive(file)
				}
			}
			l, err := openLog(t.Context(), filepath.Join(t.TempDir(), LogFile("orders")), cfg)
			if err != nil {
				t.Fatal(err)
			}
			broken <- struct{}{}
			if tc.lost == kindAdmitted || tc.lost == kindBlocked {
				if err := l.commit(t.Context(), &record{Kind: tc.lost}); err == nil {
					t.Fatal("the record of a failed sync was taken")
				}
			} else {
				l.hand(&record{Kind: tc.lost, Counts: map[string]uint64{"ingress": 1}}, tc.admitted || tc.lost.owed())
			}
			l.close()
			var end *stopError
			err = l.result()
			if errors.As(err, &end) != tc.owed || tc.owed && end.refused[tc.lost] != 1 {
				t.Errorf("the stop = %v, want the lost record named: %t", err, tc.owed)
			}
		})
	}
}

// A refusal belongs to an admission when the writer had that admission as the wait
// for it ended.
func TestTimedOutAdmissionOwesItsRefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stalled := make(chan struct{})
		cfg := logSettings(Storage{})
		cfg.syncFile = afterOpening(func(file *os.File) error {
			<-stalled
			return syncActive(file)
		})
		l, err := openLog(t.Context(), filepath.Join(t.TempDir(), LogFile("orders")), cfg)
		if err != nil {
			t.Fatal(err)
		}
		// Both wait before the sync has stalled the log: the writer has the first.
		var ended [2]chan error
		for i := range ended {
			ended[i] = make(chan error, 1)
			go func() { ended[i] <- l.commit(t.Context(), &record{Kind: kindAdmitted}) }()
			synctest.Wait()
		}
		for turn, want := range []bool{true, false} {
			err := <-ended[turn]
			if !errors.Is(err, errLogTimeout) || errors.Is(err, errLogTaken) != want {
				t.Errorf("admission %d during a stalled sync = %v, want a timeout, with the record in the writer: %t", turn, err, want)
			}
		}
		close(stalled)
		l.close()
		if err := l.result(); err != nil {
			t.Error(err)
		}
	})
}

// A request whose admission timed out in the writer can have that admission in the
// log, so the refusal it got is owed.
func TestStopNamesTheLostRefusalOfATimedOutAdmission(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		stalled := make(chan struct{})
		first := true
		cfg := logSettings(Storage{})
		cfg.syncFile = afterOpening(func(file *os.File) error {
			if first {
				first = false
				<-stalled
				return errors.New("sync failed")
			}
			return syncActive(file)
		})
		l, err := openLog(t.Context(), filepath.Join(t.TempDir(), LogFile("orders")), cfg)
		if err != nil {
			t.Fatal(err)
		}
		table, err := newTable([]Operation{{ID: "ping", API: "orders", Method: http.MethodGet, Target: "/ping", Count: 2, Window: time.Minute}})
		if err != nil {
			t.Fatal(err)
		}
		g := &Guard{api: "orders", log: l, table: table, limiter: newLimiter()}
		w := httptest.NewRecorder()
		g.Wrap(http.NotFoundHandler()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("an admission during a stalled sync got %d, want 503", w.Code)
		}
		close(stalled)
		var end *stopError
		if err := g.Close(); !errors.As(err, &end) || end.refused[kindRejected] != 1 || end.unsaved != 0 {
			t.Errorf("the stop = %v, want the lost refusal named and its loss saved", err)
		}
	})
}

// An admission can be saved and its request still be refused, when no file is left for
// the next record. Of all the refusals lost then, only that one is owed.
func TestStopNamesTheLostRefusalOfASavedAdmission(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	cfg := small(Storage{})
	cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if armed.CompareAndSwap(true, false) {
			if err := os.WriteFile(name, []byte("another program's file"), perm); err != nil {
				return nil, err
			}
		}
		return os.OpenFile(name, flag, perm)
	}
	l, err := openLog(t.Context(), filepath.Join(t.TempDir(), LogFile("orders")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	table, err := newTable([]Operation{{ID: "ping", API: "orders", Method: http.MethodGet, Target: "/ping", Count: 100, Window: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	g := &Guard{api: "orders", log: l, table: table, limiter: newLimiter()}
	h := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	get := func(path string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w.Code
	}
	armed.Store(true)
	for n := 0; get("/ping") == http.StatusOK; n++ {
		if n > 20 {
			t.Fatal("no request was refused")
		}
	}
	for range 3 { // refused without an admission
		if code := get("/ping"); code != http.StatusServiceUnavailable {
			t.Errorf("a request without a log got %d", code)
		}
	}
	var end *stopError
	if err := g.Close(); !errors.As(err, &end) || end.refused[kindRejected] != 1 {
		t.Errorf("the stop = %v, want one lost refusal named", err)
	}
}

// onlyLostOutcomes reports a stop that did all its work, and is incomplete for
// outcomes alone, at most as many as the run lost.
func onlyLostOutcomes(end *stopError, lost uint64) bool {
	var n uint64
	for name, count := range end.refused {
		// A refusal is an outcome when it ends a request whose admission is saved.
		if name != kindHandled && name != kindRejected {
			return false
		}
		n += count
	}
	return end.ended && !end.late && end.cause == nil && end.unsaved == 0 && n > 0 && n <= lost
}

func TestOnlyLostOutcomesExcuseAStop(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		end  stopError
		want bool
	}{
		"lost outcomes":        {stopError{ended: true, refused: map[kind]uint64{kindHandled: 2}}, true},
		"both outcomes":        {stopError{ended: true, refused: map[kind]uint64{kindHandled: 1, kindRejected: 1}}, true},
		"more than were lost":  {stopError{ended: true, refused: map[kind]uint64{kindHandled: 2, kindRejected: 1}}, false},
		"nothing named":        {stopError{ended: true}, false},
		"another kind":         {stopError{ended: true, refused: map[kind]uint64{kindBlocked: 1}}, false},
		"outcomes and another": {stopError{ended: true, refused: map[kind]uint64{kindHandled: 1, kindBlocked: 1}}, false},
		"still at work":        {stopError{refused: map[kind]uint64{kindHandled: 1}}, false},
	} {
		if got := onlyLostOutcomes(&test.end, 2); got != test.want {
			t.Errorf("%s: %t, want %t", name, got, test.want)
		}
	}
}
