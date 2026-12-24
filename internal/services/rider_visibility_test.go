// Tests of a rider's access to the detail of an order on the job board.
// A rider reads the detail only after the pickup.

package services

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestRiderOrderDetailVisibility(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	// The seed's one ready order without a rider.
	const id = "ORD-1004"

	w := serviceRequest(s, fixture{method: "GET", path: "/orders/jobs", subject: "rider-01", roles: "RIDER"})
	var board struct {
		Available []Order `json:"available"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &board) != nil {
		t.Fatalf("jobs: %d %s", w.Code, w.Body)
	}
	listed := false
	for _, order := range board.Available {
		if order.ID == id {
			listed = true
			break
		}
	}
	if !listed {
		t.Fatalf("jobs do not list %s: %s", id, w.Body)
	}

	w = serviceRequest(s, fixture{method: "GET", path: "/orders/detail/" + id, subject: "rider-01", roles: "RIDER"})
	if w.Code != http.StatusNotFound {
		t.Fatalf("detail before pickup: %d %s", w.Code, w.Body)
	}

	w = serviceRequest(s, fixture{method: "POST", path: "/orders/pickup/" + id, subject: "rider-01", roles: "RIDER"})
	if w.Code != http.StatusOK {
		t.Fatalf("pickup: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(s, fixture{method: "GET", path: "/orders/detail/" + id, subject: "rider-01", roles: "RIDER"})
	var detail struct {
		Order Order `json:"order"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &detail) != nil || detail.Order.ID != id {
		t.Fatalf("own detail: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(s, fixture{method: "GET", path: "/orders/detail/" + id, subject: "rider-02", roles: "RIDER"})
	if w.Code != http.StatusNotFound {
		t.Fatalf("assigned detail: %d %s", w.Code, w.Body)
	}
}
