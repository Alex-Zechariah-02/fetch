// The compensation worker reaches every pending release: keys Inventory
// keeps refusing hold back no other key, a failed key is tried again while
// new keys keep pending, and a key pends at most one try at a time.

package services

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestCompensationReachesEveryPendingRelease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, released := releaseBubble(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
			if strings.HasPrefix(key, "refused-") {
				w.WriteHeader(http.StatusServiceUnavailable)
				return false
			}
			return true
		})
		d.locked(func() {
			// "waiting" is due after four times releaseWorkers refused keys.
			// The bubble's clock stands still, so their due time says so.
			for i := range 4 * releaseWorkers {
				d.pendAt(fmt.Sprintf("refused-%02d", i), time.Now().Add(-time.Nanosecond))
			}
			d.pend("waiting")
		})
		// No refused key is due again before a second has passed.
		awaitRelease(t, released, "waiting", time.Second/2)
	})
}

// A try of a key a request released first sends no second release, whether the
// try is still queued or a worker has taken it already.
func TestCompensationTurnWithNothingPending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, released := releaseBubble(t, func(http.ResponseWriter, *http.Request, string) bool { return true })
		d.locked(func() {
			d.pend("released")
			if !d.release(t.Context(), "released", time.Now().Add(cleanupTimeout)) {
				t.Error("the request's release failed")
			}
			d.attempt("released", d.epoch)
			d.pend("other")
		})
		awaitRelease(t, released, "other", 5*time.Second)
		awaitIdle(t, d)
		if n := released.count("released"); n != 1 {
			t.Fatalf("released was sent %d times, want once", n)
		}
	})
}

// A taken try and a second request leave the key to the request under way, so
// that request's failure must queue the key again: no other try is left.
func TestTakenTryLeavesFailedRequestQueued(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var d *orders
		var calls atomic.Int64
		d, released := releaseBubble(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
			call := calls.Add(1)
			if call == 1 {
				d.locked(func() {
					d.attempt(key, d.epoch)
					d.release(t.Context(), key, time.Now().Add(cleanupTimeout))
				})
			}
			if call <= releaseCalls {
				w.WriteHeader(http.StatusServiceUnavailable)
				return false
			}
			return true
		})
		d.locked(func() {
			d.pend("held")
			if key, _, _ := d.take(time.Now()); key != "held" {
				t.Errorf("took %q, want held", key)
			}
			if d.release(t.Context(), "held", time.Now().Add(cleanupTimeout)) {
				t.Error("the refused release settled")
			}
		})
		awaitRelease(t, released, "held", 5*time.Second)
		awaitIdle(t, d)
		if n := calls.Load(); n != releaseCalls+1 {
			t.Errorf("Inventory was called %d times, want %d", n, releaseCalls+1)
		}
	})
}

// Requests and the worker release the same keys at once, and Inventory
// refuses each key's first try: whoever made it, the key is released.
func TestCompensationRacesRequests(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		calls := map[string]int{}
		d, released := releaseBubble(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
			mu.Lock()
			calls[key]++
			refused := calls[key] <= releaseCalls
			mu.Unlock()
			if refused {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return !refused
		})
		var requests sync.WaitGroup
		for i := range 2 * releaseWorkers {
			key := fmt.Sprintf("key-%03d", i)
			d.locked(func() { d.pend(key) })
			requests.Go(func() {
				d.locked(func() { d.release(t.Context(), key, time.Now().Add(cleanupTimeout)) })
			})
		}
		requests.Wait()
		awaitIdle(t, d)
		for i := range 2 * releaseWorkers {
			if key := fmt.Sprintf("key-%03d", i); released.count(key) == 0 {
				t.Errorf("%s was never released", key)
			}
		}
		d.locked(func() {
			if n := len(d.pendingRelease); n != 0 {
				t.Errorf("%d releases still pend, want none", n)
			}
		})
	})
}

func TestCompensationDrainsMultipleBatchesWithoutBackoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// releaseWorkers + 5 keys force a second wave, which only a freed
		// slot's signal may start: the idle tick would be a fake-time wait.
		total := int64(releaseWorkers + 5)
		done := make(chan struct{})
		var count atomic.Int64
		s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
		d, ok := s.data.(*orders)
		if !ok {
			t.Fatalf("orders data is %T", s.data)
		}
		d.inventory.http.Transport = atOnce(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodDelete && count.Add(1) == total {
				close(done)
			}
			return held(r), nil
		})
		started := time.Now()
		d.locked(func() {
			for i := range int(total) {
				d.pend(fmt.Sprintf("key-%03d", i))
			}
		})
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
			t.Fatalf("drained only %d of %d successful releases; successful batches must not wait", count.Load(), total)
		}
		if elapsed := time.Since(started); elapsed >= releaseTick {
			t.Fatalf("%d releases took %v: the second wave waited on the idle tick", total, elapsed)
		}
	})
}

// Pending releases overlap: a worker that ran them one after another could
// never see two in flight.
func TestCompensationReleasesOverlap(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		overlapped := make(chan struct{})
		var once sync.Once
		var inflight atomic.Int64
		d, _ := releaseBubble(t, func(_ http.ResponseWriter, r *http.Request, _ string) bool {
			if inflight.Add(1) == 2 {
				once.Do(func() { close(overlapped) })
			}
			// Held for less than the client's internalTimeout, so a release never
			// times out and retries into an overlap of its own.
			select {
			case <-overlapped:
			case <-time.After(internalTimeout / 4):
			case <-r.Context().Done():
			}
			inflight.Add(-1)
			return true
		})
		d.locked(func() {
			for i := range 4 {
				d.pend(fmt.Sprintf("key-%d", i))
			}
		})
		select {
		case <-overlapped:
		case <-time.After(5 * time.Second):
			t.Fatal("no two pending releases were in flight together")
		}
	})
}

// A key pended again while its try is queued is released once.
func TestPendingKeyJoinsSnapshot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d, released := releaseBubble(t, func(http.ResponseWriter, *http.Request, string) bool { return true })
		d.locked(func() {
			d.pend("twice")
			d.pend("twice")
		})
		awaitRelease(t, released, "twice", 5*time.Second)
		awaitIdle(t, d)
		if n := released.count("twice"); n != 1 {
			t.Fatalf("twice was sent %d times, want once", n)
		}
	})
}

// A key whose release failed is released after its own backoff while new
// keys keep pending, so arrivals never starve it.
func TestFailedKeyRejoinsSnapshot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var refused atomic.Int64
		d, released := releaseBubble(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
			// Both calls of the first try are refused, so only a second try releases it.
			if key == "flaky" && refused.Add(1) <= releaseCalls {
				w.WriteHeader(http.StatusServiceUnavailable)
				return false
			}
			return true
		})
		d.locked(func() { d.pend("flaky") })
		stop := make(chan struct{})
		arrived := make(chan struct{})
		go func() {
			defer close(arrived)
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				case <-time.After(5 * time.Millisecond):
				}
				d.locked(func() { d.pend(fmt.Sprintf("arrival-%05d", i)) })
			}
		}()
		// The first try fails and the next waits one second.
		awaitRelease(t, released, "flaky", 3*time.Second)
		close(stop)
		<-arrived
	})
}

// A pend after close marks the key pending but starts no worker: WaitGroup.Go
// beside Wait can panic.
func TestPendAfterCloseStartsNoWorker(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	s.close()
	d.locked(func() {
		d.pend("late")
		if d.retrying {
			t.Fatal("pend after close started the worker")
		}
	})
}
