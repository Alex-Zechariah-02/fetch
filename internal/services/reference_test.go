// Tests of a ticket's order reference: every ID Orders makes is accepted for
// its own customer, and anything else that is not such an ID is refused.

package services

import (
	"net/http"
	"strings"
	"testing"
)

func TestTicketOrderReference(t *testing.T) {
	t.Parallel()
	ordersAPI := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d, ok := ordersAPI.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", ordersAPI.data)
	}
	d.locked(func() {
		d.list = append(d.list, Order{ID: "ORD-10000", Customer: "cust-001", Status: "placed"})
		d.index["ORD-10000"] = len(d.list) - 1
	})
	s := supportWith(t, ordersAPI)
	for _, tc := range []struct {
		order, contains string
		status          int
	}{
		{"ORD-10000", "TKT-", http.StatusCreated},
		{"ORD-1001", "TKT-", http.StatusCreated},
		// The longest form (19 digits) passes the form check; Orders has no such order.
		{"ORD-1234567890123456789", "invalid_order", http.StatusUnprocessableEntity},
		{"ORD-1", "invalid_request", http.StatusBadRequest},
		{"ORD-12345678901234567890", "invalid_request", http.StatusBadRequest},
		{"ORX-1001", "invalid_request", http.StatusBadRequest},
		{"ORD-١٢٣٤", "invalid_request", http.StatusBadRequest},
	} {
		t.Run(tc.order, func(t *testing.T) {
			body := `{"subject":"Delivery question","message":"Where is it?","order":"` + tc.order + `"}`
			w := serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: body, subject: "cust-001", roles: "CUSTOMER"})
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.contains) {
				t.Fatalf("%s: %d %s", tc.order, w.Code, w.Body)
			}
		})
	}
}
