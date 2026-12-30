// Security log health state: recovery stays unavailable on failed writes,
// legal and illegal state transitions, and concurrent lock-free reads.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// A failed log.recovered write never lets a concurrent reader observe the log
// as available between clearing the old failure flag and setting the next one.
func TestLogHealthStaysUnavailableDuringFailedRecovery(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "orders-security.log")
	l := newLog(path, logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	l.file.Close()
	if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
		t.Fatalf("log failure response: %v", err)
	}
	if l.currentHealth() != healthNoSpace {
		t.Fatal("a full disk did not move the log to healthNoSpace")
	}

	var stop atomic.Bool
	var sawHealthy atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		for !stop.Load() {
			if !l.unavailable() {
				sawHealthy.Add(1)
			}
		}
	}()

	for range 5000 {
		if l.currentHealth() == healthDown && !l.moveHealth(healthDown, healthNoSpace) {
			stop.Store(true)
			<-done
			t.Fatal("failed to move healthDown -> healthNoSpace")
		}
		retryNow(l)
		if l.ready() {
			stop.Store(true)
			<-done
			t.Fatal("ready succeeded on a closed log file")
		}
	}
	stop.Store(true)
	<-done
	if n := sawHealthy.Load(); n != 0 {
		t.Fatalf("unavailable() read false %d times during failed recovery writes", n)
	}
}

// A log that lost its active file to a full disk reopens it before the
// recovery record, which keeps the storage_space reason.
func TestSpaceRecoveryReopensMissingFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := newLog(filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err := l.open(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if l.file != nil {
			if err := l.file.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := l.file.Close(); err != nil {
		t.Fatal(err)
	}
	l.file = nil
	if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
		t.Fatalf("log failure response: %v", err)
	}
	if l.currentHealth() != healthNoSpace {
		t.Fatal("a full disk did not move the log to healthNoSpace")
	}
	retryNow(l)
	if !l.ready() {
		t.Fatal("ready did not recover the log without its file")
	}
	rs := records(t, dir)
	if len(rs) == 0 {
		t.Fatal("the log folder holds no records")
	}
	last := rs[len(rs)-1]
	if last.Kind != kindRecovered {
		t.Fatalf("last record kind = %q, want %q", last.Kind, kindRecovered)
	}
	if last.Reason == "sync_failed" {
		t.Fatal("a full disk was reported as a failed sync")
	}
	if last.Reason != "storage_space" {
		t.Fatalf("recovered reason = %q, want storage_space", last.Reason)
	}
}

// A failed write starts a retryEvery wait: ready() is refused one nanosecond
// before it ends and recovers once it has passed.
func TestRetryWaitsForItsInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		l := newLog(filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
		if err := l.open(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if l.file != nil {
				if err := l.file.Close(); err != nil {
					t.Error(err)
				}
			}
		}()
		if err := l.fail(fullDisk()); !errors.Is(err, errLogFailed) {
			t.Fatalf("log failure response: %v", err)
		}
		synctest.Sleep(retryEvery - 1)
		if l.ready() {
			t.Fatal("ready retried the write before retryEvery passed")
		}
		synctest.Sleep(time.Nanosecond)
		if !l.ready() {
			t.Fatal("ready did not retry the write at retryEvery")
		}
	})
}

// Every state move in the health table is accepted and updates healthState,
// every disallowed move and stale expected state is refused, and concurrent
// readers observe only valid health states.
func TestLogHealthTransitions(t *testing.T) {
	t.Parallel()
	allStates := []logHealth{healthWriting, healthRotating, healthFull, healthDown, healthNoSpace, healthOpening, healthConflict, healthFailed, healthLost}
	allowed := map[[2]logHealth]bool{
		{healthWriting, healthRotating}: true,
		{healthWriting, healthFull}:     true,
		{healthWriting, healthDown}:     true,
		{healthWriting, healthNoSpace}:  true,
		{healthRotating, healthWriting}: true,
		{healthRotating, healthFull}:    true,
		{healthRotating, healthDown}:    true,
		{healthRotating, healthNoSpace}: true,
		{healthFull, healthWriting}:     true,
		{healthDown, healthWriting}:     true,
		{healthDown, healthDown}:        true,
		{healthDown, healthNoSpace}:     true,
		{healthNoSpace, healthWriting}:  true,
		{healthNoSpace, healthNoSpace}:  true,
		{healthNoSpace, healthDown}:     true,
		{healthOpening, healthWriting}:  true,
		{healthOpening, healthConflict}: true,
		{healthOpening, healthDown}:     true,
		{healthOpening, healthFailed}:   true,
		{healthConflict, healthOpening}: true,
		{healthConflict, healthFailed}:  true,
	}
	for _, state := range []logHealth{healthWriting, healthRotating, healthFull, healthDown, healthNoSpace, healthOpening} {
		allowed[[2]logHealth{state, healthLost}], allowed[[2]logHealth{healthLost, state}] = true, true
	}

	for _, from := range allStates {
		for _, to := range allStates {
			l := &securityLog{}
			l.health.Store(int32(from))
			want := allowed[[2]logHealth{from, to}]
			got := l.moveHealth(from, to)
			if got != want {
				t.Errorf("moveHealth(%d, %d) = %v, want %v", from, to, got, want)
			}
			wantAfter := from
			if want {
				wantAfter = to
			}
			if after := l.currentHealth(); after != wantAfter {
				t.Errorf("after moveHealth(%d, %d): state %d, want %d", from, to, after, wantAfter)
			}
		}
	}

	// Wrong expected state is refused even for a legal edge.
	l := &securityLog{}
	if l.moveHealth(healthDown, healthWriting) || l.currentHealth() != healthWriting {
		t.Fatalf("wrong expected state succeeded: health=%d", l.currentHealth())
	}
	// Unknown state refuses every transition.
	l.health.Store(99)
	if l.moveHealth(logHealth(99), healthWriting) {
		t.Fatal("unknown state transitioned to healthWriting")
	}

	// unavailable() holds for every state but healthWriting and healthRotating.
	wantUnavailable := map[logHealth]bool{
		healthWriting:  false,
		healthRotating: false,
		healthFull:     true,
		healthDown:     true,
		healthNoSpace:  true,
		healthOpening:  true,
		healthConflict: true,
		healthFailed:   true,
		healthLost:     true,
	}
	for s, want := range wantUnavailable {
		l.health.Store(int32(s))
		if got := l.unavailable(); got != want {
			t.Errorf("state %d: unavailable() = %v, want %v", s, got, want)
		}
	}

	// Concurrent transitions and reads stay race-free and valid.
	l = &securityLog{}
	var wg sync.WaitGroup
	var stop atomic.Bool
	for range 4 {
		wg.Go(func() {
			for !stop.Load() {
				s := l.currentHealth()
				_ = l.unavailable()
				if s < healthWriting || s > healthNoSpace {
					t.Errorf("invalid health state %d", s)
					return
				}
			}
		})
	}
	for range 2000 {
		l.moveHealth(healthWriting, healthRotating)
		l.moveHealth(healthRotating, healthFull)
		l.moveHealth(healthFull, healthWriting)
		l.moveHealth(healthWriting, healthDown)
		l.moveHealth(healthDown, healthNoSpace)
		l.moveHealth(healthNoSpace, healthDown)
		l.moveHealth(healthDown, healthWriting)
	}
	stop.Store(true)
	wg.Wait()
}

// Closing a log after reopen failed and left l.file nil never panics.
func TestCloseAfterFailedReopenDoesNotPanic(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var opens atomic.Int32
	path := filepath.Join(dir, "orders-security.log")
	cfg := logSettings(Storage{})
	// Only reopens of the active file are blocked; the log's lock file opens through the same seam.
	cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if name == path && opens.Add(1) > 1 {
			return nil, errors.New("reopen blocked")
		}
		return os.OpenFile(name, flag, perm)
	}
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Trigger healthDown and a failing reopen through the writer goroutine.
	l.moveHealth(healthWriting, healthDown)
	if err := l.commit(t.Context(), &record{Kind: "request.admitted"}); err == nil {
		t.Fatal("commit succeeded despite blocked reopen")
	}
	l.close()
}

func BenchmarkLogHealth(b *testing.B) {
	dir := b.TempDir()
	l, err := openLog(b.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		b.Fatal(err)
	}
	defer l.close()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if l.unavailable() {
			b.Fatal("healthy log read unavailable")
		}
	}
}
