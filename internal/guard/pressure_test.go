// The security log under pressure: the queue's last quarter kept for
// admissions, losses reported at close, rotation at exactly the size bound,
// and request records timed in milliseconds.

package guard

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
	"github.com/Alex-Zechariah-02/fetch/internal/timetest"
)

// Refusals fill at most three quarters of the queue; admissions may use the
// rest, and past a full queue nothing is queued.
func TestLogKeepsQuarterForAdmissions(t *testing.T) {
	t.Parallel()
	l := &securityLog{queue: make(chan entry, queueSize)}
	for range queueSize - queueSize/4 {
		l.note(&record{Kind: "request.rejected"})
	}
	if lost := l.lost.Load(); lost != 0 {
		t.Fatalf("%d refusals lost below three quarters of the queue", lost)
	}
	l.note(&record{Kind: "request.rejected"})
	if lost := l.lost.Load(); lost != 1 {
		t.Fatalf("a refusal past three quarters of the queue: lost %d, want 1", lost)
	}
	for i := range queueSize / 4 {
		if !l.enqueue(&record{Kind: "request.admitted"}, make(chan error, 1), new(atomic.Int32)) {
			t.Fatalf("admission %d refused within the admissions' quarter", i)
		}
	}
	if l.enqueue(&record{Kind: "request.admitted"}, make(chan error, 1), new(atomic.Int32)) {
		t.Fatal("an admission queued past a full queue")
	}
}

// Records lost since the last batch are written in a loss record at close,
// and a closed log refuses every commit.
func TestLogReportsLossAtClose(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := newLog(filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	r := &record{Seq: l.seq.Add(1), Time: time.Now().UTC(), Kind: "request.admitted", Method: "GET", Path: "/orders"}
	if err := l.write([]entry{{line: appendRecord(nil, r)}}); err != nil {
		t.Fatal(err)
	}
	// Two refusals the full queue could not take, as note counts them.
	for range queueSize {
		state := new(atomic.Int32)
		state.Store(entryWithdrawn)
		l.enqueue(&record{Kind: "request.admitted"}, make(chan error, 1), state)
	}
	l.note(&record{Kind: "request.rejected"})
	l.note(&record{Kind: "request.rejected"})
	go l.run()
	l.close()
	if err := admit(l, "GET"); !errors.Is(err, errLogFailed) {
		t.Fatalf("a commit after close: %v, want %v", err, errLogFailed)
	}
	all := records(t, dir)
	if len(all) == 0 {
		t.Fatal("no records")
	}
	if last := all[len(all)-1]; last.Kind != "log.loss" || last.Lost != 2 {
		t.Fatalf("last record %s with lost %d, want log.loss with lost 2", last.Kind, last.Lost)
	}
}

// A batch that brings the active file to exactly its size bound rotates it;
// one that stays below does not. Record lengths vary with their time, so
// each fresh log aims its configured bound at two records.
func TestLogRotatesAtItsBound(t *testing.T) {
	t.Parallel()
	probeDir := t.TempDir()
	probe, err := openLog(t.Context(), filepath.Join(probeDir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(probe, "GET"); err != nil {
		probe.close()
		t.Fatal(err)
	}
	line := probe.written.Load()
	probe.close()

	for range 20 {
		dir := t.TempDir()
		bound := 2 * line
		cfg := logSettings(Storage{})
		cfg.limit = bound
		l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := admit(l, "GET"); err != nil {
			l.close()
			t.Fatal(err)
		}
		first := l.written.Load()
		if first >= bound {
			l.close()
			line = first
			continue
		}
		rotated, err := securitylog.Scan(dir, "orders-security.log")
		if err != nil {
			l.close()
			t.Fatal(err)
		}
		if len(rotated) != 0 {
			l.close()
			t.Fatalf("the active file rotated at %d bytes, below its bound of %d", first, bound)
		}
		if err := admit(l, "GET"); err != nil {
			l.close()
			t.Fatal(err)
		}
		rotated, err = securitylog.Scan(dir, "orders-security.log")
		if err != nil {
			l.close()
			t.Fatal(err)
		}
		if len(rotated) == 0 {
			got := l.written.Load()
			l.close()
			if got >= bound {
				t.Fatalf("the active file reached its bound of %d bytes without rotating", bound)
			}
			line = got - first
			continue
		}
		info, err := os.Stat(rotated[0].Path())
		l.close()
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() == bound {
			return
		}
		line = info.Size() - first
	}
	t.Fatal("no batch ended exactly at the bound in 20 tries")
}

// A refusal's and an outcome's duration_ms are milliseconds since the
// request arrived.
func TestRecordDurationsInMilliseconds(t *testing.T) {
	t.Parallel()
	g, path := testGuard(t)
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := timetest.Elapse(r.Context(), 20*time.Millisecond); err != nil {
			t.Errorf("the handler pause ended early: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	})
	handler := g.Wrap(slow)
	start := time.Now()
	want := []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests}
	for i := range 3 {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ping", nil))
		if recorder.Code != want[i] {
			t.Fatalf("request %d answered %d, want %d", i, recorder.Code, want[i])
		}
	}
	elapsed := float64(time.Since(start)) / float64(time.Millisecond)
	g.log.close()
	handled, rejected := 0, 0
	for _, r := range records(t, filepath.Dir(path)) {
		if r.Kind == "request.handled" {
			handled++
			if r.DurationMS < 20 || r.DurationMS > elapsed {
				t.Fatalf("outcome duration %.3f ms, want 20 to %.3f", r.DurationMS, elapsed)
			}
		} else if r.Kind == "request.rejected" {
			rejected++
			if r.DurationMS > elapsed {
				t.Fatalf("refusal duration %.3f ms, want at most %.3f", r.DurationMS, elapsed)
			}
		}
	}
	if handled != 2 || rejected != 1 {
		t.Fatalf("%d outcomes and %d refusals, want 2 and 1", handled, rejected)
	}
}
