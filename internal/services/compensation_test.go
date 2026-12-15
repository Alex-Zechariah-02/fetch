// The compensation worker reaches every pending release: keys Inventory
// keeps refusing hold back no other key, a failed key is tried again while
// new keys keep pending, and a key pends at most one try at a time.

package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompensationReachesEveryPendingRelease(t *testing.T) {
	t.Parallel()
	released := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/internal/reservations/")
		if r.Method != http.MethodDelete || strings.HasPrefix(key, "refused-") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		select {
		case released <- key:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: server.URL})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.locked(func() {
		// "waiting" pends after four times releaseWorkers refused keys.
		for i := range 4 * releaseWorkers {
			d.pend(fmt.Sprintf("refused-%02d", i))
		}
		d.pend("waiting")
	})
	select {
	case key := <-released:
		if key != "waiting" {
			t.Fatalf("released %q, want waiting", key)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a release behind keys Inventory keeps refusing was never tried")
	}
}

// A queued try of a key a request released first sends no second release.
func TestCompensationTurnWithNothingPending(t *testing.T) {
	t.Parallel()
	d, released := releaseServer(t, func(http.ResponseWriter, *http.Request, string) bool { return true })
	d.locked(func() {
		d.pend("released")
		if !d.release(t.Context(), "released", time.Now().Add(cleanupTimeout)) {
			t.Error("the request's release failed")
		}
		d.pend("other")
	})
	awaitRelease(t, released, "other", 5*time.Second)
	awaitIdle(t, d)
	if n := released.count("released"); n != 1 {
		t.Fatalf("released was sent %d times, want once", n)
	}
}

func TestCompensationDrainsMultipleBatchesWithoutBackoff(t *testing.T) {
	t.Parallel()
	total := int64(69)
	done := make(chan struct{})
	var count atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if count.Add(1) == total {
			close(done)
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: server.URL})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	started := time.Now()
	d.locked(func() {
		for i := range int(total) {
			d.pend(fmt.Sprintf("key-%03d", i))
		}
	})
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		t.Fatalf("drained only %d of %d successful releases in %v; successful batches must not wait", count.Load(), total, time.Since(started))
	}
}

// Pending releases overlap: a worker that ran them one after another could
// never see two in flight.
func TestCompensationReleasesOverlap(t *testing.T) {
	t.Parallel()
	overlapped := make(chan struct{})
	var once sync.Once
	var inflight atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if inflight.Add(1) == 2 {
			once.Do(func() { close(overlapped) })
		}
		// Held for less than the client's internalTimeout, so a release never
		// times out and retries into an overlap of its own.
		select {
		case <-overlapped:
		case <-time.After(internalTimeout / 4):
		}
		inflight.Add(-1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: server.URL})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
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
}

// A key pended again while its try is queued is released once.
func TestPendingKeyJoinsSnapshot(t *testing.T) {
	t.Parallel()
	d, released := releaseServer(t, func(http.ResponseWriter, *http.Request, string) bool { return true })
	d.locked(func() {
		d.pend("twice")
		d.pend("twice")
	})
	awaitRelease(t, released, "twice", 5*time.Second)
	awaitIdle(t, d)
	if n := released.count("twice"); n != 1 {
		t.Fatalf("twice was sent %d times, want once", n)
	}
}

// A key whose release failed is released after its own backoff while new
// keys keep pending, so arrivals never starve it.
func TestFailedKeyRejoinsSnapshot(t *testing.T) {
	t.Parallel()
	var refused atomic.Int64
	d, released := releaseServer(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
		// Both calls of the first try are refused, so only a second try releases it.
		if key == "flaky" && refused.Add(1) <= 2 {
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
