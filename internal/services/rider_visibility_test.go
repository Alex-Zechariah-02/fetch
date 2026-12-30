// Tests of a rider's access to the detail of an order on the job board.
// A rider reads the detail only after the pickup.

package services

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestRiderOrderDetailVisibility(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	// The seed's one ready order without a rider.
	const id = "ORD-1004"

	w := serviceRequest(s, fixture{method: "GET", path: "/orders/jobs", subject: "rider-01", roles: "RIDER"})
	var board struct {
		Available []Job `json:"available"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &board) != nil {
		t.Fatalf("jobs: %d %s", w.Code, w.Body)
	}
	at := slices.IndexFunc(board.Available, func(job Job) bool { return job.ID == id })
	if at < 0 {
		t.Fatalf("jobs do not list %s: %s", id, w.Body)
	}
	waiting, text := board.Available[at], w.Body.String()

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
	// The board gave the area of the order and neither its street nor its customer.
	order := detail.Order
	if waiting.Address != (Area{order.Address.Postcode, order.Address.City}) || strings.Contains(text, order.Address.Line1) || strings.Contains(text, order.Customer) {
		t.Errorf("the board showed %+v of %+v: %s", waiting.Address, order.Address, text)
	}
	w = serviceRequest(s, fixture{method: "GET", path: "/orders/detail/" + id, subject: "rider-02", roles: "RIDER"})
	if w.Code != http.StatusNotFound {
		t.Fatalf("assigned detail: %d %s", w.Code, w.Body)
	}
}
