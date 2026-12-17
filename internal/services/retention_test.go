// Orders dropped by retention while they still hold stock have their
// reservations released, as a platform releases an expired order's hold.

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

// createdAt is order i's creation time in the pacing tests: 50 orders
// together, then a gap, then one every step.
func createdAt(base time.Time, i int, gap, step time.Duration) time.Time {
	if i < 50 {
		return base
	}
	return base.Add(gap + time.Duration(i-50)*step)
}

func TestTrimPacesReleasesAsOrdersArrived(t *testing.T) {
	// Serial: a burst of releaseWorkers new connections can fill Windows'
	// listen backlog, and beside other tests the retried connects pass the
	// client's timeout.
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
	spacing := cleanupTimeout / measureOrders
	base := time.Now()
	var before, after time.Time
	d.locked(func() {
		for i := range 2 * measureOrders {
			if i == 2*measureOrders-1 {
				before = time.Now()
			}
			id := fmt.Sprintf("ORD-%04d", d.next)
			d.list = append(d.list, Order{ID: id, Status: "placed", CreatedAt: createdAt(base, i, 1500*time.Millisecond, spacing)})
			d.index[id] = len(d.list) - 1
			d.reservations[id] = fmt.Sprintf("key-%04d", i)
			d.next++
			d.trim()
			if i == 2*measureOrders-1 {
				after = time.Now()
			}
		}
		for i := range measureOrders {
			key := fmt.Sprintf("key-%04d", i)
			due := d.pendingRelease[key].due
			offset := createdAt(base, i, 1500*time.Millisecond, spacing).Sub(base)
			if earliest := before.Add(offset); due.Before(earliest) {
				t.Errorf("%s due %v, before %v", key, due, earliest)
			}
			if latest := after.Add(offset); due.After(latest) {
				t.Errorf("%s due %v, after %v", key, due, latest)
			}
		}
	})
	select {
	case <-done:
	case <-time.After(maxReleaseDelay + cleanupTimeout):
		t.Fatal("the dropped orders' releases did not all reach Inventory")
	}
	awaitIdle(t, d)
	mu.Lock()
	for i := range measureOrders {
		key := fmt.Sprintf("key-%04d", i)
		at, seen := arrived[key]
		if !seen {
			t.Errorf("%s was never released", key)
			continue
		}
		if earliest := before.Add(createdAt(base, i, 1500*time.Millisecond, spacing).Sub(base)); at.Before(earliest) {
			t.Errorf("%s released at %v, ahead of its due %v", key, at, earliest)
		}
	}
	mu.Unlock()
	d.locked(func() {
		if len(d.pendingRelease) != 0 {
			t.Errorf("%d releases still pending, want none", len(d.pendingRelease))
		}
	})
}

// A batch that spans more than maxReleaseDelay is spread over maxReleaseDelay
// by arrival offset: orders placed together go together, and a long gap stays
// a gap.
func TestTrimCapsReleasePace(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders, Measure: true})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	base := time.Now()
	d.locked(func() {
		var before, after time.Time
		for i := range 2 * measureOrders {
			if i == 2*measureOrders-1 {
				before = time.Now()
			}
			id := fmt.Sprintf("ORD-%04d", d.next)
			d.list = append(d.list, Order{ID: id, Status: "placed", CreatedAt: createdAt(base, i, time.Hour, time.Minute)})
			d.index[id] = len(d.list) - 1
			d.reservations[id] = fmt.Sprintf("key-%04d", i)
			d.next++
			d.trim()
			if i == 2*measureOrders-1 {
				after = time.Now()
			}
		}
		for i := range measureOrders {
			key := fmt.Sprintf("key-%04d", i)
			due := d.pendingRelease[key].due
			minutes := 0
			if i >= 50 {
				minutes = 60 + i - 50
			}
			share := maxReleaseDelay * time.Duration(minutes) / time.Duration(60+measureOrders-1-50)
			if earliest := before.Add(share - time.Microsecond); due.Before(earliest) {
				t.Errorf("%s due %v, before %v", key, due, earliest)
			}
			if latest := after.Add(share + time.Microsecond); due.After(latest) {
				t.Errorf("%s due %v, after %v", key, due, latest)
			}
		}
	})
}

// A dropped order whose wallet refund is uncertain is released at once.
func TestTrimReleasesRefundsAtOnce(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders, Measure: true})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	spacing := cleanupTimeout / measureOrders
	base := time.Now()
	d.locked(func() {
		d.refunds["key-0500"] = refund{"cust-001", 100}
		var before, after time.Time
		for i := range 2 * measureOrders {
			if i == 2*measureOrders-1 {
				before = time.Now()
			}
			id := fmt.Sprintf("ORD-%04d", d.next)
			d.list = append(d.list, Order{ID: id, Customer: "cust-001", Payment: paymentWallet, Total: 100, Status: "placed", CreatedAt: base.Add(time.Duration(i) * spacing)})
			d.index[id] = len(d.list) - 1
			d.reservations[id] = fmt.Sprintf("key-%04d", i)
			d.next++
			d.trim()
			if i == 2*measureOrders-1 {
				after = time.Now()
			}
		}
		if due := d.pendingRelease["key-0500"].due; due.Before(before) {
			t.Errorf("key-0500 due %v, before %v", due, before)
		}
		if due := d.pendingRelease["key-0500"].due; due.After(after) {
			t.Errorf("key-0500 due %v, after %v", due, after)
		}
		if due, earliest := d.pendingRelease["key-0501"].due, before.Add(501*(cleanupTimeout/measureOrders)); due.Before(earliest) {
			t.Errorf("key-0501 due %v, before %v", due, earliest)
		}
	})
}
