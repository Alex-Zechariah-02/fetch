// The seed's references across services: a seed ticket names an order the
// Orders seed holds for the same customer.

package services

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestSeedTicketNamesItsOrder(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	orders := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: unusedOrders})
	support := supportWith(t, orders)
	w := serviceRequest(support, fixture{method: "GET", path: "/support/ticket/TKT-1001", subject: "support-01", roles: "SUPPORT"})
	var answer struct {
		Ticket Ticket `json:"ticket"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil {
		t.Fatalf("ticket: %d %s", w.Code, w.Body)
	}
	if answer.Ticket.Order == nil {
		t.Fatal("TKT-1001 names no order")
	}
	for _, order := range seedOrders() {
		if order.ID == *answer.Ticket.Order && order.Customer == answer.Ticket.Customer {
			return
		}
	}
	t.Errorf("no seed order is %s of %s", *answer.Ticket.Order, answer.Ticket.Customer)
}
