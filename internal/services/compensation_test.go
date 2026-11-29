// The compensation worker reaches every pending release: keys Inventory
// keeps refusing do not hold back the ones after them.

package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
	d := s.data.(*orders)
	t.Cleanup(d.close)
	d.locked(func() {
		// "waiting" sorts after every refused key, so a worker that always
		// starts at the first sorted key never reaches it.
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
	d := s.data.(*orders)
	t.Cleanup(d.close)
	d.locked(func() {
		d.resume = "released"
		if turn := d.turn(); len(turn) != 0 || d.resume != "released" {
			t.Errorf("empty turn %v moved its place to %q", turn, d.resume)
		}
	})
}
