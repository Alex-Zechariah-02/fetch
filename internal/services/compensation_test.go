// The compensation worker reaches every pending release: keys Inventory
// keeps refusing do not hold back the ones after them.

package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
		// "waiting" sorts after every refused key, past the first sorted turn.
		for i := range retryBatch {
			d.pendingRelease[fmt.Sprintf("refused-%02d", i)] = true
		}
		d.pendingRelease["waiting"] = true
		d.retrying = true
	})
	go d.retry()
	select {
	case key := <-released:
		if key != "waiting" {
			t.Fatalf("released %q, want waiting", key)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a release behind keys Inventory keeps refusing was never tried")
	}
}

// A turn that finds nothing pending (a request released the last key first)
// tries nothing and keeps its place.
func TestCompensationTurnWithNothingPending(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.locked(func() {
		d.resume = "released"
		if turn := d.turn(); len(turn) != 0 || d.resume != "released" {
			t.Errorf("empty turn %v moved its place to %q", turn, d.resume)
		}
	})
}

func TestCompensationDrainsMultipleBatchesWithoutBackoff(t *testing.T) {
	t.Parallel()
	total := int64(2*retryBatch + 5)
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
	d.locked(func() {
		for i := range int(total) {
			d.pendingRelease[fmt.Sprintf("key-%03d", i)] = true
		}
		d.retrying = true
	})
	started := time.Now()
	d.workers.Go(d.retry)
	select {
	case <-done:
	case <-time.After(1500 * time.Millisecond):
		t.Fatalf("drained only %d of %d successful releases in %v; successful batches must not wait", count.Load(), total, time.Since(started))
	}
}

// The releases of one turn overlap: a worker that ran them one after another
// could never see two in flight.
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
			d.pendingRelease[fmt.Sprintf("key-%d", i)] = true
		}
		d.retrying = true
	})
	d.workers.Go(d.retry)
	select {
	case <-overlapped:
	case <-time.After(5 * time.Second):
		t.Fatal("no two releases of one turn were in flight together")
	}
}

// A key that pends while the snapshot holds keys joins that snapshot rather
// than waiting for the next refill.
func TestPendingKeyJoinsSnapshot(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.locked(func() {
		d.queue = []string{"a"}
		d.pendingRelease["a"] = true
		d.pend("z")
		if !slices.Equal(d.queue, []string{"a", "z"}) {
			t.Fatalf("queue is %v, want [a z]", d.queue)
		}
	})
}

// A key whose release failed rejoins the snapshot behind the keys taken
// after it, so arrivals that keep the snapshot full never starve it.
func TestFailedKeyRejoinsSnapshot(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.locked(func() {
		d.queue = []string{"b"}
		d.pendingRelease["a"] = true
		d.pendingRelease["b"] = true
		d.pend("a")
		if !slices.Equal(d.queue, []string{"b", "a"}) {
			t.Fatalf("queue is %v, want [b a]", d.queue)
		}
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
