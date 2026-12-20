// One release that Inventory keeps refusing, or holds open, backs off or
// waits alone: a release that pends meanwhile is tried at once, and many
// slow releases drain together.

package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// releases counts the keys a stand-in Inventory released, and signals each.
type releases struct {
	mu      sync.Mutex
	keys    map[string]int
	changed chan struct{}
}

func (r *releases) add(key string) {
	r.mu.Lock()
	r.keys[key]++
	r.mu.Unlock()
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func (r *releases) count(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keys[key]
}

// answerReleased answers a release as Inventory does when the release freed
// no held stock: 200 with readable held and known members.
func answerReleased(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(`{"released": true, "held": false, "known": true}`)); err != nil {
		t.Errorf("answering a release: %v", err)
	}
}

// releaseServer is a stand-in Inventory whose answer to each release is
// decided by answer; it counts every key it released with answerReleased.
func releaseServer(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, key string) bool) (*orders, *releases) {
	released := &releases{keys: map[string]int{}, changed: make(chan struct{}, 1)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, found := strings.CutPrefix(r.URL.Path, "/internal/reservations/")
		if r.Method != http.MethodDelete || !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !answer(w, r, key) {
			return
		}
		released.add(key)
		answerReleased(t, w)
	}))
	t.Cleanup(server.Close)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: server.URL})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	return d, released
}

// awaitRelease fails t unless key is released within limit.
func awaitRelease(t *testing.T, released *releases, key string, limit time.Duration) {
	t.Helper()
	deadline := time.After(limit)
	for released.count(key) == 0 {
		select {
		case <-released.changed:
		case <-deadline:
			t.Fatalf("%s was not released within %v", key, limit)
		}
	}
}

// awaitIdle fails t unless the compensation worker, and every release it
// started, ends within five seconds. Nothing may pend meanwhile.
func awaitIdle(t *testing.T, d *orders) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		d.workers.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the compensation worker did not end")
	}
}

func TestFailedReleaseDelaysNoOther(t *testing.T) {
	t.Parallel()
	refusals := make(chan time.Time, 64)
	d, released := releaseServer(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
		if key != "refused" {
			return true
		}
		refusals <- time.Now()
		w.WriteHeader(http.StatusServiceUnavailable)
		return false
	})
	d.locked(func() { d.pend("refused") })
	// Three failed tries of two calls each: a worker that backed off as a
	// whole would now sleep four seconds.
	var at [6]time.Time
	deadline := time.After(10 * time.Second)
	for i := range at {
		select {
		case at[i] = <-refusals:
		case <-deadline:
			t.Fatal("the refused release was not tried three times")
		}
	}
	// The refused key itself waits one second, then two, between its tries.
	if gap := at[2].Sub(at[1]); gap < 900*time.Millisecond {
		t.Errorf("second try %v after the first, want about one second", gap)
	}
	if gap := at[4].Sub(at[3]); gap < 1900*time.Millisecond {
		t.Errorf("third try %v after the second, want about two seconds", gap)
	}
	d.locked(func() { d.pend("healthy") })
	awaitRelease(t, released, "healthy", time.Second)
}

func TestSlowReleaseDelaysNoOther(t *testing.T) {
	t.Parallel()
	hold := make(chan struct{})
	held := make(chan struct{}, 1)
	d, released := releaseServer(t, func(_ http.ResponseWriter, r *http.Request, key string) bool {
		if key != "slow" {
			return true
		}
		select {
		case held <- struct{}{}:
		default:
		}
		select {
		case <-hold:
		case <-r.Context().Done():
		}
		return true
	})
	// Runs before the service closes, so close need not wait out the held release.
	t.Cleanup(func() { close(hold) })
	d.locked(func() { d.pend("slow") })
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("the slow release was never tried")
	}
	d.locked(func() { d.pend("healthy") })
	awaitRelease(t, released, "healthy", time.Second)
}

// Releases that each take Inventory 200 ms drain together: 160 of them within
// two seconds needs at least 16 in flight, as one checkout burst's expiries do.
func TestCompensationDrainsSlowReleasesTogether(t *testing.T) {
	// Serial: a burst of releaseWorkers new connections can fill Windows'
	// listen backlog, and beside other tests the retried connects pass the
	// client's timeout.
	const total = 160
	d, released := releaseServer(t, func(_ http.ResponseWriter, r *http.Request, _ string) bool {
		select {
		case <-time.After(200 * time.Millisecond):
		case <-r.Context().Done():
			// Orders gave up on this call and tries the key again: it saw no release.
			return false
		}
		return true
	})
	started := time.Now()
	d.locked(func() {
		for i := range total {
			d.pend(fmt.Sprintf("slow-%03d", i))
		}
	})
	for i := range total {
		awaitRelease(t, released, fmt.Sprintf("slow-%03d", i), 2*time.Second-time.Since(started))
	}
}

func TestFailedReleaseQueuesOneRetry(t *testing.T) {
	t.Parallel()
	d, _ := releaseServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) bool {
		w.WriteHeader(http.StatusServiceUnavailable)
		return false
	})
	d.locked(func() {
		d.pendingRelease["refused"] = backoff{}
		d.attempt("refused", d.epoch)
		if d.queue.Len() != 1 {
			t.Fatalf("a failed try queued %d tries, want one", d.queue.Len())
		}
		if !d.queue[0].due.Equal(d.pendingRelease["refused"].due) {
			t.Errorf("queued try due %v, want the pending release's %v", d.queue[0].due, d.pendingRelease["refused"].due)
		}
	})
}

// "later" holds the worker asleep for thirty seconds: the retried "refused",
// due in one, reaches Inventory only if queuing it woke the worker.
func TestFailedReleaseRetryWakesWorker(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	tries := 0
	d, released := releaseServer(t, func(w http.ResponseWriter, _ *http.Request, key string) bool {
		if key != "refused" {
			return true
		}
		mu.Lock()
		tries++
		failed := tries <= 2
		mu.Unlock()
		if failed {
			w.WriteHeader(http.StatusServiceUnavailable)
			return false
		}
		return true
	})
	d.locked(func() {
		d.pendAt("later", time.Now().Add(maxReleaseDelay))
		d.pend("refused")
	})
	awaitRelease(t, released, "refused", 3*time.Second)
}
