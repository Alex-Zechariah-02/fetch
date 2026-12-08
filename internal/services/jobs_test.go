// Tests of the rider job board: one page of ready jobs, oldest first, and
// the cap on the deliveries one rider carries.

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// riderOrders is an Orders service holding count more ready, unassigned orders.
func riderOrders(t *testing.T, count int) (*Service, *orders) {
	t.Helper()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.locked(func() {
		for range count {
			id := fmt.Sprintf("ORD-%04d", d.next)
			d.list = append(d.list, Order{ID: id, Status: "ready", Merchant: "MER-001", Customer: "cust-001"})
			d.index[id] = len(d.list) - 1
			d.next++
		}
	})
	return s, d
}

func TestRiderJobsPage(t *testing.T) {
	t.Parallel()
	s, d := riderOrders(t, 60)
	ready := []string{}
	d.locked(func() {
		for _, order := range d.list {
			if order.Status == "ready" && order.Rider == nil {
				ready = append(ready, order.ID)
			}
		}
	})
	type page struct {
		Available []Order `json:"available"`
		Mine      []Order `json:"mine"`
		Next      string  `json:"next"`
	}
	read := func(path string) page {
		w := serviceRequest(s, fixture{method: "GET", path: path, subject: "rider-01", roles: "RIDER"})
		var got page
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return got
	}
	ids := func(orders []Order) []string {
		out := []string{}
		for _, order := range orders {
			out = append(out, order.ID)
		}
		return out
	}
	first := read("/orders/jobs")
	if !slices.Equal(ids(first.Available), ready[:50]) || first.Next != ready[49] {
		t.Fatalf("first page %v next %q, want the 50 oldest of %v", ids(first.Available), first.Next, ready)
	}
	second := read("/orders/jobs?after=" + first.Next)
	if !slices.Equal(ids(second.Available), ready[50:]) || second.Next != "" {
		t.Fatalf("second page %v next %q, want %v", ids(second.Available), second.Next, ready[50:])
	}
	// A page exactly as long as the jobs left has no next.
	exact := read("/orders/jobs?limit=" + strconv.Itoa(len(ready)-50) + "&after=" + first.Next)
	if !slices.Equal(ids(exact.Available), ready[50:]) || exact.Next != "" {
		t.Fatalf("exact page %v next %q, want %v", ids(exact.Available), exact.Next, ready[50:])
	}
	for _, query := range []string{"limit=0", "limit=101", "limit=05", "after=ORD-0000", "page=2"} {
		t.Run(query, func(t *testing.T) {
			w := serviceRequest(s, fixture{method: "GET", path: "/orders/jobs?" + query, subject: "rider-01", roles: "RIDER"})
			if w.Code != http.StatusBadRequest {
				t.Fatalf("%s: %d %s", query, w.Code, w.Body)
			}
		})
	}
}

func TestPickupDeliveryLimit(t *testing.T) {
	t.Parallel()
	// The contract's cap: a rider carries at most 20 orders.
	const limit = 20
	s, d := riderOrders(t, limit+2)
	ids := []string{}
	d.locked(func() {
		for _, order := range d.list[len(d.list)-limit-2:] {
			ids = append(ids, order.ID)
		}
	})
	pickup := func(id, rider string) *httptest.ResponseRecorder {
		return serviceRequest(s, fixture{method: "POST", path: "/orders/pickup/" + id, subject: rider, roles: "RIDER"})
	}
	for _, id := range ids[:limit] {
		if w := pickup(id, "rider-01"); w.Code != http.StatusOK {
			t.Fatalf("pickup %s: %d %s", id, w.Code, w.Body)
		}
	}
	if w := pickup(ids[limit], "rider-01"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "delivery_limit") {
		t.Fatalf("pickup past the limit: %d %s", w.Code, w.Body)
	}
	if w := pickup(ids[limit+1], "rider-02"); w.Code != http.StatusOK {
		t.Fatalf("another rider: %d %s", w.Code, w.Body)
	}
	if w := serviceRequest(s, fixture{method: "POST", path: "/orders/deliver/" + ids[0], subject: "rider-01", roles: "RIDER"}); w.Code != http.StatusOK {
		t.Fatalf("deliver: %d %s", w.Code, w.Body)
	}
	if w := pickup(ids[limit], "rider-01"); w.Code != http.StatusOK {
		t.Fatalf("pickup after a delivery: %d %s", w.Code, w.Body)
	}
}
