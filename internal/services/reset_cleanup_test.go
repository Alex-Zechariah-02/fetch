// Orders reset keeps its cleanup at Inventory: the reservations its old data
// still holds, its pending releases and a release under way are released
// by the reset (kept pending while Inventory is down), and a reservation
// Inventory already consumed is settled.

package services

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// inventoryReleases is a stand-in Inventory that answers every release with
// status and records the keys released.
func inventoryReleases(t *testing.T, status int) (string, func() []string) {
	var mu sync.Mutex
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, found := strings.CutPrefix(r.URL.Path, "/internal/reservations/")
		if r.Method != http.MethodDelete || !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		keys = append(keys, key)
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(server.Close)
	return server.URL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(keys)
	}
}

func TestResetReleasesOwnReservations(t *testing.T) {
	t.Parallel()
	url, released := inventoryReleases(t, http.StatusOK)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: url})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.locked(func() {
		for id, status := range map[string]string{"ORD-9001": "placed", "ORD-9002": "picked_up", "ORD-9003": "delivered", "ORD-9004": "cancelled"} {
			d.list = append(d.list, Order{ID: id, Status: status})
			d.reservations[id] = "held-" + id
		}
		d.reindex()
		d.pendingRelease["pending-key"] = true
		d.releasing["inflight-key"] = true
	})
	if w := controlAnswer(s, http.MethodPost, "/reset"); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	want := []string{"held-ORD-9001", "held-ORD-9002", "inflight-key", "pending-key"}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		got := slices.Sorted(slices.Values(released()))
		if slices.Equal(got, want) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := slices.Sorted(slices.Values(released())); !slices.Equal(got, want) {
		t.Fatalf("released after reset %v, want %v", got, want)
	}
	var pending int
	for time.Now().Before(deadline) {
		d.locked(func() { pending = len(d.pendingRelease) })
		if pending == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pending != 0 {
		t.Fatalf("%d releases still pending after Inventory confirmed every one", pending)
	}
}

func TestResetWithInventoryDownKeepsReleasesPending(t *testing.T) {
	t.Parallel()
	url, released := inventoryReleases(t, http.StatusServiceUnavailable)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: url})
	d := s.data.(*orders)
	var pending int
	started := time.Now()
	d.locked(func() {
		for _, key := range []string{"down-1", "down-2", "down-3"} {
			d.pendingRelease[key] = true
		}
	})
	if w := controlAnswer(s, http.MethodPost, "/reset"); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	d.locked(func() { pending = len(d.pendingRelease) })
	if pending != 3 || len(released()) == 0 || time.Since(started) > 3*cleanupTimeout {
		t.Fatalf("reset with Inventory down: %d pending, %d calls, %v", pending, len(released()), time.Since(started))
	}
}

func TestReleaseOfConsumedReservationSettles(t *testing.T) {
	t.Parallel()
	url, released := inventoryReleases(t, http.StatusConflict)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: url})
	d := s.data.(*orders)
	var settled bool
	var pending int
	d.locked(func() {
		settled = d.release(t.Context(), "consumed-key", time.Now().Add(cleanupTimeout))
		pending = len(d.pendingRelease)
	})
	if !settled || pending != 0 || len(released()) != 1 {
		t.Fatalf("release of a consumed reservation: settled %v, pending %d, calls %v", settled, pending, released())
	}
}
