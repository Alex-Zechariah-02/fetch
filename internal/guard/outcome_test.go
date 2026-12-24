// An admitted request always gets one truthful outcome: a panicking handler
// is recorded as failed, and a timed-out admission is withdrawn.

package guard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// A handler that panics leaves an outcome record (decision failed, 500)
// instead of an admission without one.
func TestPanicRecordsOutcome(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders-security.log")
	log, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	table, err := newTable([]Operation{{ID: "ping", API: "orders", Method: http.MethodGet, Target: "/ping", Count: 100, Window: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	g := &Guard{api: "orders", log: log, table: table, limiter: newLimiter()}
	panicking := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("handler failure") })
	w := httptest.NewRecorder()
	func() {
		defer func() {
			if got := recover(); got != "handler failure" {
				t.Fatalf("panic %v, want handler failure", got)
			}
		}()
		g.Wrap(panicking).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
	}()
	if w.Body.Len() != 0 {
		t.Fatalf("a panicking handler wrote %d bytes", w.Body.Len())
	}
	log.close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"kind":"request.handled"`) || !strings.Contains(string(data), `"decision":"failed","status":500`) {
		t.Fatalf("no failed outcome recorded:\n%s", data)
	}
}

// An admission whose wait ended before the writer took it is withdrawn and
// never written.
func TestCommitWithdrawsOnTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "orders-security.log")
	l := newLog(path, logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.commit(ctx, &record{Kind: "request.admitted", RequestID: "late"}); !errors.Is(err, errLogTimeout) {
		t.Fatalf("commit: %v", err)
	}
	go l.run()
	l.close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "late") {
		t.Fatalf("withdrawn admission written:\n%s", data)
	}
}

// A writer that takes no record within commitWait, as one held in a slow sync,
// gets the request refused 503 before its handler, and the refusal's record
// names the wait.
func TestStalledLogRefusesRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "orders-security.log")
		l := newLog(path, logSettings(Storage{}))
		if err := l.open(); err != nil {
			t.Fatal(err)
		}
		table, err := newTable([]Operation{{ID: "ping", API: "orders", Method: http.MethodGet, Target: "/ping", Count: 100, Window: time.Minute}})
		if err != nil {
			t.Fatal(err)
		}
		g := &Guard{api: "orders", log: l, table: table, limiter: newLimiter()}
		w := httptest.NewRecorder()
		start := time.Now()
		g.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("the handler ran without a synced admission")
		})).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
		if waited := time.Since(start); w.Code != http.StatusServiceUnavailable || waited != commitWait {
			t.Errorf("answer %d after %v, want 503 after %v", w.Code, waited, commitWait)
		}
		go l.run()
		l.close()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), string(kindAdmitted)) || !strings.Contains(string(data), `"reason":"log_timeout"`) {
			t.Errorf("records of a refused request:\n%s", data)
		}
	})
}

// Informational 1xx headers do not overwrite the final HTTP status recorded.
func TestStatusRecorderIgnoresInformationalStatus(t *testing.T) {
	t.Parallel()
	inner := &headerLog{ResponseWriter: httptest.NewRecorder()}
	rec := &statusRecorder{ResponseWriter: inner}
	rec.WriteHeader(http.StatusEarlyHints)
	rec.WriteHeader(http.StatusCreated)
	if rec.status != http.StatusCreated {
		t.Fatalf("recorded status %d, want %d", rec.status, http.StatusCreated)
	}
	if want := []int{http.StatusEarlyHints, http.StatusCreated}; !slices.Equal(inner.codes, want) {
		t.Fatalf("forwarded statuses %v, want %v", inner.codes, want)
	}
}

// headerLog keeps every status written to it; httptest.ResponseRecorder
// keeps only the first, an informational one here.
type headerLog struct {
	http.ResponseWriter
	codes []int
}

func (h *headerLog) WriteHeader(status int) {
	h.codes = append(h.codes, status)
}

// A handler that only writes sends 200, as does one that never answers:
// code reports http.StatusOK whenever WriteHeader recorded nothing.
func TestStatusRecorderCodeDefaultsToOK(t *testing.T) {
	t.Parallel()
	silent := &statusRecorder{ResponseWriter: httptest.NewRecorder()}
	if got := silent.code(); got != http.StatusOK {
		t.Fatalf("code without a call = %d, want %d", got, http.StatusOK)
	}
	written := &statusRecorder{ResponseWriter: httptest.NewRecorder()}
	if _, err := written.Write([]byte("body")); err != nil {
		t.Fatal(err)
	}
	if got := written.code(); got != http.StatusOK {
		t.Fatalf("code after Write without WriteHeader = %d, want %d", got, http.StatusOK)
	}
}
