// Orders' bound on releases in flight, counted at its client. A burst keeps
// at most releaseWorkers calls while Inventory overstays or loses an answer.

package services

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// flight counts the calls Orders holds in flight, not the stand-in's handlers.
type flight struct {
	next   http.RoundTripper
	mu     sync.Mutex
	active int
	peak   int
}

func (f *flight) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.active++
	f.peak = max(f.peak, f.active)
	f.mu.Unlock()
	response, err := f.next.RoundTrip(r)
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
	return response, err
}

// watch wraps the Inventory client's transport: no call runs before a test's first pend.
func watch(d *orders) *flight {
	f := &flight{next: d.inventory.http.Transport}
	d.inventory.http.Transport = f
	return f
}

func TestCompensationBoundsReleasesInFlight(t *testing.T) {
	// Serial: a burst of releaseWorkers new connections can fill Windows'
	// listen backlog, and beside other tests the retried connects pass the
	// client's timeout.
	d, released := releaseServer(t, func(_ http.ResponseWriter, r *http.Request, _ string) bool {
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
	f.mu.Lock()
	if f.peak > releaseWorkers {
		t.Errorf("%d releases were in flight at once, want at most %d", f.peak, releaseWorkers)
	}
	f.mu.Unlock()
	d.locked(func() {
		if len(d.pendingRelease) != 0 {
			t.Errorf("%d releases still pend, want none", len(d.pendingRelease))
		}
		if len(d.releasing) != 0 {
			t.Errorf("%d releases still run, want none", len(d.releasing))
		}
	})
}

func TestCompensationBoundsCallsWhenInventoryOverstays(t *testing.T) {
	// Serial: a burst of releaseWorkers new connections can fill Windows'
	// listen backlog, and beside other tests the retried connects pass the
	// client's timeout.
	gate := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	tried := map[string]bool{}
	d, released := releaseServer(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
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
	f.mu.Lock()
	if f.peak > releaseWorkers {
		t.Errorf("%d releases were in flight at once, want at most %d", f.peak, releaseWorkers)
	}
	f.mu.Unlock()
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
	begun   chan struct{}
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
	select {
	case h.begun <- struct{}{}:
	default:
	}
	<-h.free
	h.mu.Lock()
	h.active--
	h.mu.Unlock()
	return held(r), nil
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
	// Serial: a burst of releaseWorkers new connections can fill Windows'
	// listen backlog, and beside other tests the retried connects pass the
	// client's timeout.
	h := &holding{started: map[string]bool{}, begun: make(chan struct{}, 1), free: make(chan struct{})}
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.inventory.http.Transport = h
	t.Cleanup(func() { close(h.free) })
	d.locked(func() {
		for i := range 300 {
			d.pend(fmt.Sprintf("key-%03d", i))
		}
	})
	deadline := time.After(5 * time.Second)
filling:
	for {
		h.mu.Lock()
		count := len(h.started)
		h.mu.Unlock()
		if count > 256 {
			t.Fatalf("%d releases started, want 256", count)
		}
		if count == 256 {
			break
		}
		select {
		case <-h.begun:
		case <-deadline:
			// begun and the deadline can both be ready: the count is read again before failing.
			h.mu.Lock()
			late := len(h.started)
			h.mu.Unlock()
			if late != 256 {
				t.Fatalf("%d releases started, want 256", late)
			}
			break filling
		}
	}
	<-time.After(2 * releaseTick)
	h.mu.Lock()
	count := len(h.started)
	active := h.active
	h.mu.Unlock()
	if count != 256 || active != 256 {
		t.Fatalf("%d releases started and %d in flight, want 256: the 257th release must wait for a free slot", count, active)
	}
	h.free <- struct{}{}
	deadline = time.After(5 * time.Second)
refilling:
	for {
		h.mu.Lock()
		count := len(h.started)
		h.mu.Unlock()
		if count > 257 {
			t.Fatalf("%d releases started, want 257", count)
		}
		if count == 257 {
			break
		}
		select {
		case <-h.begun:
		case <-deadline:
			h.mu.Lock()
			late := len(h.started)
			h.mu.Unlock()
			if late != 257 {
				t.Fatalf("%d releases started, want 257", late)
			}
			break refilling
		}
	}
	h.mu.Lock()
	active = h.active
	h.mu.Unlock()
	if active > 256 {
		t.Errorf("%d releases in flight, want at most 256", active)
	}
}
