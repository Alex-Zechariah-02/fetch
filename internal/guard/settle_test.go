// Shutdown and queue saturation must preserve outcomes and account for losses.

package guard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestEvictionWithdrawsQueuedRecordOnTimeout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := newLog(filepath.Join(dir, LogFile("orders")), logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	err := l.commitEviction(ctx, &record{Kind: kindEvicted, File: "retained.log"}, 0)
	if !errors.Is(err, errLogTimeout) {
		t.Errorf("queued eviction: %v, want timeout", err)
	}
	go l.run()
	if err := admit(l, "GET"); err != nil {
		t.Error(err)
	}
	// Let the writer consume the dedicated slot before closing the ordinary queue.
	waitUntil(t, "the eviction slot to empty", func() bool { return len(l.evictCh) == 0 })
	l.close()
	if count(records(t, dir), kindEvicted) != 0 {
		t.Fatal("timed-out eviction wrote a record for a file that was retained")
	}
}

func TestGuardCloseRecordsOutcomeOfActiveHandler(t *testing.T) {
	t.Parallel()
	g, path := testGuard(t)
	g.stop, g.stopped = make(chan struct{}), make(chan struct{})
	go g.summarise(g.stop, g.stopped)
	entered, release, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	handler := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	response := httptest.NewRecorder()
	go func() {
		defer close(answered)
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/ping", nil))
	}()
	select {
	case <-entered:
	case <-answered:
		g.Close()
		t.Fatalf("guard refused the test request before the handler: %d", response.Code)
	}
	closed := make(chan struct{})
	go func() {
		g.Close()
		close(closed)
	}()
	// Close's requests.Lock waits behind the handler's read lock: a read
	// lock stops succeeding while it does.
	waitUntil(t, "Close to wait for the handler", func() bool {
		if g.requests.TryRLock() {
			g.requests.RUnlock()
			return false
		}
		return true
	})
	select {
	case <-closed:
		t.Error("Guard.Close returned while an admitted handler still owed its outcome")
	default:
	}
	close(release)
	<-answered
	<-closed
	if n := count(records(t, filepath.Dir(path)), kindHandled); n != 1 {
		t.Errorf("persisted outcomes = %d, want 1 from the draining handler", n)
	}
}

func TestShutdownAccountsForEveryRefusalWhenSummaryQueueIsFull(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := newLog(filepath.Join(dir, LogFile("orders")), logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	for range noteRoom {
		l.note(&record{Kind: kindHandled})
	}
	g := &Guard{api: "orders", log: l, stop: make(chan struct{}), stopped: make(chan struct{})}
	for range 5 {
		g.refusals.count("ingress", "192.0.2.7")
	}
	go g.summarise(g.stop, g.stopped)
	close(g.stop)
	<-g.stopped
	go l.run()
	l.close()
	var lost uint64
	for _, r := range records(t, dir) {
		if r.Kind == kindLoss {
			lost += r.Lost
		}
	}
	if lost != 5 {
		t.Fatalf("dropped summary accounted for %d refusals, want 5", lost)
	}
}
