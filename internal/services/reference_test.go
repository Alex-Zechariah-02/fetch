// Tests of a ticket's order reference: every ID Orders makes is accepted for
// its own customer, and anything else that is not such an ID is refused.

package services

import (
	"strings"
	"testing"
)

func TestTicketOrderReference(t *testing.T) {
	t.Parallel()
	ordersAPI := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d := ordersAPI.data.(*orders)
	t.Cleanup(d.close)
	d.locked(func() {
		d.list = append(d.list, Order{ID: "ORD-10000", Customer: "cust-001", Status: "placed"})
		d.index["ORD-10000"] = len(d.list) - 1
	})
	s := supportWith(t, ordersAPI)
	for _, tc := range []struct {
		order, contains string
		status          int
	}{
		{"ORD-10000", "TKT-", 201},
		{"ORD-1001", "TKT-", 201},
		// The longest form (19 digits) passes the form check; Orders has no such order.
		{"ORD-1234567890123456789", "invalid_order", 422},
		{"ORD-1", "invalid_request", 400},
		{"ORD-12345678901234567890", "invalid_request", 400},
		{"ORX-1001", "invalid_request", 400},
		{"ORD-١٢٣٤", "invalid_request", 400},
	} {
		t.Run(tc.order, func(t *testing.T) {
			body := `{"subject":"Delivery question","message":"Where is it?","order":"` + tc.order + `"}`
			w := serviceRequest(s, "POST", "/support/tickets", body, "cust-001", "CUSTOMER", "")
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.contains) {
				t.Fatalf("%s: %d %s", tc.order, w.Code, w.Body)
			}
		})
	}
}
