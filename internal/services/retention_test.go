// Orders dropped by retention while they still hold stock have their
// reservations released, as a platform releases an expired order's hold.

package services

import (
	"fmt"
	"testing"
)

func TestDroppedOrdersReleaseHeldStock(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders, Measure: true})
	d := s.data.(*orders)
	t.Cleanup(d.close)
	statuses := []string{"placed", "accepted", "ready", "picked_up", "delivered", "cancelled"}
	d.locked(func() {
		for i := range 2 * measureOrders {
			id := fmt.Sprintf("ORD-%04d", d.next)
			d.list = append(d.list, Order{ID: id, Status: statuses[i%len(statuses)]})
			d.index[id] = len(d.list) - 1
			d.reservations[id] = fmt.Sprintf("key-%04d", i)
			d.next++
			d.trim()
		}
		held := 0
		for i := range measureOrders {
			key := fmt.Sprintf("key-%04d", i)
			holds := statuses[i%len(statuses)] != "delivered" && statuses[i%len(statuses)] != "cancelled"
			if d.pendingRelease[key] != holds {
				t.Errorf("%s (%s) pending release %t, want %t", key, statuses[i%len(statuses)], d.pendingRelease[key], holds)
			}
			if holds {
				held++
			}
		}
		if len(d.pendingRelease) != held || !d.retrying {
			t.Errorf("%d pending releases, worker running %t; want %d and true", len(d.pendingRelease), d.retrying, held)
		}
	})
}
