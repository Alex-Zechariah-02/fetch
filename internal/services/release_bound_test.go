// Orders' bound on releases in flight, counted at its client. A burst keeps
// at most releaseWorkers calls while Inventory overstays or loses an answer,
// and reaches that many when Inventory answers.

package services

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// flight counts calls in flight: at Orders' client as its transport, or in the
// stand-in's handler through enter and leave.
type flight struct {
	next   http.RoundTripper
	mu     sync.Mutex
	active int
	peak   int
}

func (f *flight) enter() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active++
	f.peak = max(f.peak, f.active)
}

func (f *flight) leave() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active--
}

// most returns the most calls that were in flight at once.
func (f *flight) most() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peak
}

func (f *flight) RoundTrip(r *http.Request) (*http.Response, error) {
	f.enter()
	defer f.leave()
	return f.next.RoundTrip(r)
}

// watch wraps the Inventory client's transport: no call runs before a test's first pend.
func watch(d *orders) *flight {
	f := &flight{next: d.inventory.http.Transport}
	d.inventory.http.Transport = f
	return f
}

func TestCompensationBoundsReleasesInFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// A call that waits for a connection counts at the client but never reaches the handler.
		var served flight
		d, released := releasePiped(t, func(_ http.ResponseWriter, r *http.Request, _ string) bool {
			served.enter()
			defer served.leave()
			// Held long enough for the queued releases to pile up, well inside the client's timeout.
			select {
			case <-time.After(internalTimeout / 4):
			case <-r.Context().Done():
				// Orders gave up on this call and tries the key again: it saw no release.
				return false
			}
			return true
		})
		f := watch(d)
		started := time.Now()
		d.locked(func() {
			for i := range 3 * releaseWorkers {
				d.pend(fmt.Sprintf("key-%02d", i))
			}
		})
		for i := range 3 * releaseWorkers {
			awaitRelease(t, released, fmt.Sprintf("key-%02d", i), 30*time.Second-time.Since(started))
		}
		awaitIdle(t, d)
		if sent, handled := f.most(), served.most(); sent != releaseWorkers || handled != releaseWorkers {
			t.Errorf("at most %d releases were in flight at once and %d reached Inventory at once, want %d for both", sent, handled, releaseWorkers)
		}
		d.locked(func() {
			if len(d.pendingRelease) != 0 {
				t.Errorf("%d releases still pend, want none", len(d.pendingRelease))
			}
			if len(d.releasing) != 0 {
				t.Errorf("%d releases still run, want none", len(d.releasing))
			}
		})
	})
}

func TestCompensationBoundsCallsWhenInventoryOverstays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		var once sync.Once
		var mu sync.Mutex
		tried := map[string]bool{}
		d, released := releasePiped(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
			mu.Lock()
			second := tried[key]
			tried[key] = true
			mu.Unlock()
			if second {
				once.Do(func() { close(gate) })
				return true
			}
			// A first try is held past its caller's timeout. A 503, not an empty
			// 200, answers a caller that still waits, so Orders tries again.
			<-gate
			w.WriteHeader(http.StatusServiceUnavailable)
			return false
		})
		// A failed test may see no second try: held first tries must still end.
		t.Cleanup(func() { once.Do(func() { close(gate) }) })
		f := watch(d)
		started := time.Now()
		// Twice the bound: the surplus waits while every first try overstays.
		d.locked(func() {
			for i := range 2 * releaseWorkers {
				d.pend(fmt.Sprintf("key-%02d", i))
			}
		})
		for i := range 2 * releaseWorkers {
			awaitRelease(t, released, fmt.Sprintf("key-%02d", i), 30*time.Second-time.Since(started))
		}
		awaitIdle(t, d)
		if peak := f.most(); peak > releaseWorkers {
			t.Errorf("%d releases were in flight at once, want at most %d", peak, releaseWorkers)
		}
	})
}

func TestLostReleaseAnswerSettlesOnce(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	tries := 0
	answered := make(chan struct{})
	d, _ := releaseServer(t, func(_ http.ResponseWriter, r *http.Request, key string) bool {
		if key != "lost" {
			t.Errorf("a try released %s, want lost", key)
		}
		mu.Lock()
		tries++
		first := tries == 1
		mu.Unlock()
		if first {
			// Orders timed out on this call: its release answer is lost.
			<-r.Context().Done()
			close(answered)
		}
		return true
	})
	watch(d)
	d.locked(func() { d.pend("lost") })
	select {
	case <-answered:
	case <-time.After(30 * time.Second):
		t.Fatal("the first release's answer never landed")
	}
	awaitIdle(t, d)
	mu.Lock()
	if tries < 2 {
		t.Errorf("%d tries of lost, want a retry after the lost answer", tries)
	}
	mu.Unlock()
	d.locked(func() {
		if _, found := d.pendingRelease["lost"]; found {
			t.Error("lost still pends its release")
		}
		if d.releasing["lost"] {
			t.Error("lost is still being released")
		}
	})
}

// holding is an Inventory transport that holds each key's first release open
// until the test frees it, past the client's timeout and the release
// deadline. A repeat call of a key answers at once, so only the test frees a
// slot.
type holding struct {
	mu      sync.Mutex
	active  int
	started map[string]bool
	free    chan struct{}
}

func (h *holding) RoundTrip(r *http.Request) (*http.Response, error) {
	key := strings.TrimPrefix(r.URL.Path, "/internal/reservations/")
	h.mu.Lock()
	if h.started[key] {
		h.mu.Unlock()
		return held(r), nil
	}
	h.started[key] = true
	h.active++
	h.mu.Unlock()
	<-h.free
	h.mu.Lock()
	h.active--
	h.mu.Unlock()
	return held(r), nil
}

// counts returns the keys whose first release started and the releases still held.
func (h *holding) counts() (started, active int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.started), h.active
}

// held is the answer to a release that holding lets go.
func held(r *http.Request) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Request:    r,
		Body:       io.NopCloser(strings.NewReader(`{"held":true,"known":true}`)),
	}
}

func TestCompensationFillsEveryReleaseSlot(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := &holding{started: map[string]bool{}, free: make(chan struct{})}
		d := releaseOrders(t, unusedOrders)
		d.inventory.http.Transport = h
		t.Cleanup(func() { close(h.free) })
		d.locked(func() {
			for i := range 300 {
				d.pend(fmt.Sprintf("key-%03d", i))
			}
		})
		synctest.Sleep(2 * releaseTick)
		if started, active := h.counts(); started != 256 || active != 256 {
			t.Fatalf("%d releases started and %d in flight, want 256: the 257th release must wait for a free slot", started, active)
		}
		h.free <- struct{}{}
		synctest.Wait()
		if started, active := h.counts(); started != 257 || active != 256 {
			t.Fatalf("%d releases started and %d in flight after one ended, want 257 and 256", started, active)
		}
	})
}
