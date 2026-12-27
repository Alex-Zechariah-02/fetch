// What a stop says of records that the log refused or lost: a record that was owed
// makes the stop incomplete, also when every worker ended in time.

package guard

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		cfg.syncFile = func(file *os.File) error {
			<-stalled
			return syncActive(file)
		}
		l, err := openLog(t.Context(), filepath.Join(t.TempDir(), LogFile("orders")), cfg)
		if err != nil {
			t.Fatal(err)
		}
		for turn, want := range []bool{true, false} {
			err := l.commit(t.Context(), &record{Kind: kindAdmitted})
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
		cfg.syncFile = func(file *os.File) error {
			if first {
				first = false
				<-stalled
				return errors.New("sync failed")
			}
			return syncActive(file)
		}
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
