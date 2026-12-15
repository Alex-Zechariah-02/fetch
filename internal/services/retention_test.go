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
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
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
			if _, pending := d.pendingRelease[key]; pending != holds {
				t.Errorf("%s (%s) pending release %t, want %t", key, statuses[i%len(statuses)], pending, holds)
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

// A customer's first Mart order stays their only free one after retention
// drops it: their count of Mart orders outlives the orders themselves.
func TestFirstMartOrderSurvivesRetention(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders, Measure: true})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	place := func(customer, merchant string) string {
		id := fmt.Sprintf("ORD-%04d", d.next)
		d.list = append(d.list, Order{ID: id, Customer: customer, Merchant: merchant, Status: "delivered"})
		d.index[id] = len(d.list) - 1
		if martOrder(d.list[len(d.list)-1]) {
			d.martOrders[customer]++
		}
		d.next++
		d.trim()
		return id
	}
	mart := Merchant{ID: "MER-005", Section: "mart", DeliveryFee: 499}
	d.locked(func() {
		first := place("cust-009", mart.ID)
		for range 2*measureOrders - 1 {
			place("cust-008", "MER-001")
		}
		if _, kept := d.index[first]; kept {
			t.Fatal("retention kept the first Mart order; the test needs it dropped")
		}
		if fee, reason := d.fee("cust-009", mart); fee != mart.DeliveryFee || reason != nil {
			t.Fatalf("after retention dropped the first Mart order: fee %d, reason %v; want %d and none", fee, reason, mart.DeliveryFee)
		}
	})
}
