// The clock of the queue: a writer that a disk blocks is seen from outside, and
// neither an idle log nor another record's progress moves the clock.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

// gatedLog is a running log whose every sync after its opening waits for one send on the channel
// until that is closed.
func gatedLog(t *testing.T) (*securityLog, chan struct{}) {
	t.Helper()
	gate := make(chan struct{})
	cfg := logSettings(Storage{})
	cfg.syncFile = afterOpening(func(file *os.File) error {
		<-gate
		return syncActive(file)
	})
	l, err := openLog(t.Context(), filepath.Join(t.TempDir(), LogFile("orders")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return l, gate
}

// queued puts a record in the queue of a log without a writer.
func queued(t *testing.T, l *securityLog) *turn {
	t.Helper()
	e := new(turn)
	if !l.enqueue(&record{Kind: kindAdmitted}, false, make(chan error, 1), e) {
		t.Fatal("the queue refused a record")
	}
	return e
}

func idleLog(t *testing.T) *securityLog {
	t.Helper()
	return newLog(filepath.Join(t.TempDir(), LogFile("orders")), logSettings(Storage{}))
}

func wantStalled(t *testing.T, l *securityLog, want bool, when string) {
	t.Helper()
	if got := l.unavailable(); got != want {
		t.Errorf("%s: unavailable is %t, want %t", when, got, want)
	}
}

func TestBlockedSyncStalls(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, gate := gatedLog(t)
		defer l.close()
		first := make(chan error, 1)
		go func() { first <- admit(l, "GET") }()
		synctest.Sleep(commitWait - 1)
		wantStalled(t, l, false, "before the limit")
		synctest.Sleep(1)
		wantStalled(t, l, true, "at the limit")
		if err := <-first; !errors.Is(err, errLogTaken) {
			t.Errorf("the blocked admission ended with %v, want %v", err, errLogTaken)
		}
		started := time.Now()
		err := admit(l, "GET")
		if waited := time.Since(started); waited != 0 || !errors.Is(err, errLogFailed) || errors.Is(err, errLogTimeout) {
			t.Errorf("an admission of a stalled log ended after %v with %v, want a refusal at once", waited, err)
		}
		if err := l.commit(t.Context(), &record{Kind: kindBlocked}); err == nil || l.refused[kindBlocked] != 1 {
			t.Errorf("a refused record that the log owes: %v, counted %d times, want 1", err, l.refused[kindBlocked])
		}
		close(gate)
		synctest.Wait()
		wantStalled(t, l, false, "after the sync")
		if err := admit(l, "GET"); err != nil {
			t.Errorf("an admission after the sync: %v", err)
		}
	})
}

func TestIdleLogStaysHealthy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, gate := gatedLog(t)
		defer l.close()
		defer close(gate)
		wantStalled(t, l, false, "before the first record")
		l.note(&record{Kind: kindAdmitted})
		gate <- struct{}{}
		synctest.Wait()
		synctest.Sleep(10 * commitWait)
		wantStalled(t, l, false, "after an idle time")
		l.note(&record{Kind: kindAdmitted})
		synctest.Sleep(commitWait - 1)
		wantStalled(t, l, false, "before the limit of the next record")
		synctest.Sleep(1)
		wantStalled(t, l, true, "at the limit of the next record")
	})
}

func TestRefusedBatchDoesNotAdvance(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		saved bool
		left  time.Duration // what the younger record's clock has left after the answer
	}{
		"refused": {saved: false, left: 3 * commitWait / 4},
		"saved":   {saved: true, left: commitWait},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				l := idleLog(t)
				queued(t, l)
				synctest.Sleep(commitWait / 4)
				queued(t, l)
				synctest.Sleep(commitWait / 4)
				l.progress.settle([]entry{<-l.queue}, tc.saved)
				synctest.Sleep(tc.left - 1)
				wantStalled(t, l, false, "before the limit")
				synctest.Sleep(1)
				wantStalled(t, l, true, "at the limit")
			})
		})
	}
}

func TestReceiptDoesNotAdvance(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l, gate := gatedLog(t)
		defer l.close()
		defer close(gate)
		receipt := make(chan error, 1)
		go func() { receipt <- l.commitReceipt(t.Context(), record{Kind: kindArchived}) }()
		synctest.Wait()
		l.note(&record{Kind: kindAdmitted})
		synctest.Sleep(commitWait / 2)
		gate <- struct{}{}
		if err := <-receipt; err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(commitWait/2 - 1)
		wantStalled(t, l, false, "before the limit")
		synctest.Sleep(1)
		wantStalled(t, l, true, "at the limit")
	})
}

// The commit has withdrawn its record and has not returned yet.
func TestWithdrawnHeadStopsCounting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := idleLog(t)
		head := queued(t, l)
		synctest.Sleep(commitWait / 2)
		queued(t, l)
		if !head.state.CompareAndSwap(entryQueued, entryWithdrawn) {
			t.Fatal("the record was not withdrawn")
		}
		synctest.Sleep(commitWait - 1)
		wantStalled(t, l, false, "before the limit of the younger record")
		synctest.Sleep(1)
		wantStalled(t, l, true, "at the limit of the younger record")
	})
}

// The queue and the writer's batch hold copies of an entry.
func TestCopiedEntryKeepsItsTurn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := idleLog(t)
		l.note(&record{Kind: kindHandled})
		synctest.Sleep(commitWait)
		wantStalled(t, l, true, "at the limit")
		batch := l.take(nil, <-l.queue)
		wantStalled(t, l, true, "in the writer")
		l.progress.settle(batch, false)
		wantStalled(t, l, false, "after the answer")
	})
}
