// Paced releases start together once per release tick, so the worker wakes
// once per tick, not once per release. No release starts much later than a
// tick after its due time.

package services

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestCompensationStartsPacedReleasesTogether(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		calls := map[string]time.Time{}
		var mu sync.Mutex
		done := make(chan struct{})
		var once sync.Once
		s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders, Measure: true})
		d, ok := s.data.(*orders)
		if !ok {
			t.Fatalf("orders data is %T", s.data)
		}
		// The stand-in transport answers each release itself and notes when the
		// call ran, so the fake clock keeps every call at its tick.
		d.inventory.http.Transport = atOnce(func(r *http.Request) (*http.Response, error) {
			key := strings.TrimPrefix(r.URL.Path, "/internal/reservations/")
			if r.Method == http.MethodDelete {
				mu.Lock()
				if _, seen := calls[key]; !seen {
					calls[key] = time.Now()
				}
				full := len(calls) >= measureOrders
				mu.Unlock()
				if full {
					once.Do(func() { close(done) })
				}
			}
			return held(r), nil
		})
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
			at, seen := calls[key]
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
		mu.Lock()
		late := 0
		for i := range measureOrders {
			key := fmt.Sprintf("key-%04d", i)
			at, seen := calls[key]
			if !seen {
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
		mu.Unlock()
		if late != 0 {
			t.Errorf("%d releases ran more than a tick and a half behind their due, want none", late)
		}
	})
}
