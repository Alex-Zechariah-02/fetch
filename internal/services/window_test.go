// Paced releases start together once per release tick, so the worker wakes
// once per tick, not once per release. No release starts much later than a
// tick after its due time.

package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// dispatches notes when Orders first sends each key's release, before any connection time.
type dispatches struct {
	next http.RoundTripper
	mu   sync.Mutex
	at   map[string]time.Time
}

func (f *dispatches) RoundTrip(r *http.Request) (*http.Response, error) {
	key := strings.TrimPrefix(r.URL.Path, "/internal/reservations/")
	f.mu.Lock()
	if _, sent := f.at[key]; !sent {
		f.at[key] = time.Now()
	}
	f.mu.Unlock()
	return f.next.RoundTrip(r)
}

func TestCompensationStartsPacedReleasesTogether(t *testing.T) {
	// Serial: a burst of releaseWorkers new connections can fill Windows' listen backlog.
	arrived := map[string]time.Time{}
	var mu sync.Mutex
	done := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, found := strings.CutPrefix(r.URL.Path, "/internal/reservations/")
		if r.Method != http.MethodDelete || !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		if _, seen := arrived[key]; !seen {
			arrived[key] = time.Now()
		}
		full := len(arrived) >= measureOrders
		mu.Unlock()
		if full {
			once.Do(func() { close(done) })
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: server.URL, Measure: true})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	sent := &dispatches{next: d.inventory.http.Transport, at: map[string]time.Time{}}
	d.inventory.http.Transport = sent
	spacing := cleanupTimeout / measureOrders
	base := time.Now()
	dues := map[string]time.Time{}
	d.locked(func() {
		for i := range 2 * measureOrders {
			id := fmt.Sprintf("ORD-%04d", d.next)
			d.list = append(d.list, Order{ID: id, Status: "placed", CreatedAt: base.Add(time.Duration(i) * spacing)})
			d.index[id] = len(d.list) - 1
			d.reservations[id] = fmt.Sprintf("key-%04d", i)
			d.next++
			d.trim()
		}
		for i := range measureOrders {
			key := fmt.Sprintf("key-%04d", i)
			dues[key] = d.pendingRelease[key].due
		}
	})
	select {
	case <-done:
	case <-time.After(maxReleaseDelay + cleanupTimeout):
		t.Fatal("the dropped orders' releases did not all reach Inventory")
	}
	times := []time.Time{}
	mu.Lock()
	for i := range measureOrders {
		key := fmt.Sprintf("key-%04d", i)
		at, seen := arrived[key]
		if !seen {
			t.Errorf("%s was never released", key)
			continue
		}
		times = append(times, at)
	}
	mu.Unlock()
	slices.SortFunc(times, time.Time.Compare)
	gaps := 0
	for i := 1; i < len(times); i++ {
		if times[i].Sub(times[i-1]) >= releaseTick/2 {
			gaps++
		}
	}
	want := int(cleanupTimeout/releaseTick) / 2
	if gaps < want {
		t.Errorf("counted %d gaps between neighbouring release times, want at least %d: the releases did not start together once per window", gaps, want)
	}
	sent.mu.Lock()
	late := 0
	for i := range measureOrders {
		key := fmt.Sprintf("key-%04d", i)
		at, seen := sent.at[key]
		if !seen {
			t.Errorf("%s's release was never sent", key)
			continue
		}
		due := dues[key]
		if at.Before(due) {
			t.Errorf("%s sent at %v, before its due %v", key, at, due)
		}
		if at.After(due.Add(releaseTick + releaseTick/2)) {
			late++
		}
	}
	sent.mu.Unlock()
	if late > measureOrders/100 {
		t.Errorf("%d releases ran more than a tick and a half behind their due, want at most %d", late, measureOrders/100)
	}
}
