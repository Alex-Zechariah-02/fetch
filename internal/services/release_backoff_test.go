// One release that Inventory keeps refusing, or holds open, backs off or
// waits alone: a release that pends meanwhile is tried at once, and many
// slow releases drain together.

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
	"testing/synctest"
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
	var at [3 * releaseCalls]time.Time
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

// One lost answer or one 503 does not cost the backoff wait: the try's second
// call runs in the same instant, and the answered release pends no retry.
func TestSecondReleaseCallComesAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int64
		s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
		d, ok := s.data.(*orders)
		if !ok {
			t.Fatalf("orders data is %T", s.data)
		}
		d.inventory.http.Transport = atOnce(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				refusal := held(r)
				refusal.StatusCode = http.StatusServiceUnavailable
				return refusal, nil
			}
			return held(r), nil
		})
		started := time.Now()
		d.locked(func() { d.pend("flaky") })
		synctest.Wait()
		if got := calls.Load(); got != releaseCalls {
			t.Fatalf("release calls: got %d, want %d", got, releaseCalls)
		}
		if elapsed := time.Since(started); elapsed != 0 {
			t.Fatalf("the second call came %v after the first, want at once", elapsed)
		}
		synctest.Sleep(cleanupTimeout)
		if got := calls.Load(); got != releaseCalls {
			t.Fatalf("the released key was tried again: %d calls, want %d", got, releaseCalls)
		}
	})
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
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		var calls []time.Duration
		s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
		d, ok := s.data.(*orders)
		if !ok {
			t.Fatalf("orders data is %T", s.data)
		}
		started := time.Now()
		d.inventory.http.Transport = atOnce(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			calls = append(calls, time.Since(started))
			mu.Unlock()
			refusal := held(r)
			refusal.StatusCode = http.StatusServiceUnavailable
			return refusal, nil
		})
		d.locked(func() { d.pend("refused") })
		synctest.Sleep(7 * time.Second / 2)
		// Each failed try queues exactly one retry, due one then two seconds
		// after it: three tries at 0, 1 and 3 seconds, releaseCalls calls each.
		var want []time.Duration
		for _, at := range []time.Duration{0, time.Second, 3 * time.Second} {
			for range releaseCalls {
				want = append(want, at)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(calls, want) {
			t.Errorf("calls at %v, want %v: one queued retry per failed try", calls, want)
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
		failed := tries <= releaseCalls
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
