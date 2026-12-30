// Personal data in the answers: a table of who may read what, held against what the
// services answer. A role that sees more than its row, or a new reading operation that
// shows personal data without a row, fails here.

package services

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// personal are the members that name a person, say where one lives or hold their words.
func personal() []string {
	return []string{"author", "author_name", "city", "customer", "customer_name", "email", "line1", "line2", "note", "postcode", "state"}
}

// collect adds to found the path of each personal member below at that holds a value.
func collect(found map[string]bool, at string, value any) {
	switch value := value.(type) {
	case []any:
		for _, element := range value {
			collect(found, at, element)
		}
	case map[string]any:
		for name, member := range value {
			if slices.Contains(personal(), name) {
				found[at+name] = true
			}
			collect(found, at+name+".", member)
		}
	}
}

func TestPersonalDataByRole(t *testing.T) {
	t.Parallel()
	order := func(at string) string {
		members := []string{"address.city", "address.line1", "address.line2", "address.postcode", "address.state", "customer", "note"}
		return at + strings.Join(members, " "+at)
	}
	person := map[string]string{"CUSTOMER": "cust-001", "MERCHANT": "merchant-001", "RIDER": "rider-01", "SUPPORT": "support-01", "OPERATIONS": "ops-01",
		"inventory.stock.read MERCHANT": "merchant-005"} // a shop whose items have a stock
	// What a role reads beside its own account. An operation without a row shows nothing personal.
	allowed := map[string]string{
		"orders.mine CUSTOMER":     order("items."),
		"orders.detail CUSTOMER":   order("order."),
		"orders.detail MERCHANT":   order("order."), // the shop packs and hands over the order
		"orders.detail RIDER":      order("order."), // after the pickup
		"orders.detail SUPPORT":    order("order."),
		"orders.detail OPERATIONS": order("order."),
		"orders.merchant MERCHANT": order("items."),
		"orders.all SUPPORT":       order("items."),
		"orders.all OPERATIONS":    order("items."),
		// Before the pickup a rider learns the area and nothing that leads to the customer.
		"orders.jobs RIDER":       "available.address.city available.address.postcode " + order("mine."),
		"support.mine CUSTOMER":   "items.customer items.customer_name",
		"support.queue SUPPORT":   "items.customer items.customer_name",
		"support.ticket CUSTOMER": "ticket.customer ticket.customer_name ticket.messages.author ticket.messages.author_name",
		"support.ticket SUPPORT":  "ticket.customer ticket.customer_name ticket.messages.author ticket.messages.author_name",
	}
	// The path that reads something as a role; an operation without one is read at its target.
	paths := map[string]string{
		"inventory.merchant": "/inventory/merchants/MER-001", "inventory.search": "/inventory/search?q=nasi", "inventory.item": "/inventory/items/ITM-501",
		"inventory.stock.read": "/inventory/stock/ITM-501",
		"orders.quote":         "/orders/quote?merchant=MER-001", "orders.detail": "/orders/detail/ORD-1001", "orders.detail RIDER": "/orders/detail/ORD-1004",
		"support.ticket": "/support/ticket/TKT-1002", "reports.merchant": "/reports/merchant?" + seedWindow(), "reports.summary": "/reports/summary?" + seedWindow(),
		"reports.sales": "/reports/sales?" + seedWindow(), "reports.top-items": "/reports/top-items?" + seedWindow(),
	}
	apis := seededAPIs(t)
	for _, op := range Operations() {
		if op.Method != http.MethodGet {
			continue
		}
		roles := op.Roles
		if op.Public() {
			roles = []string{""}
		}
		for _, role := range roles {
			name := strings.TrimSpace(op.ID + " " + role)
			path := paths[name]
			if path == "" {
				path = paths[op.ID]
			}
			if path == "" {
				path = op.Target
			}
			subject := person[name]
			if subject == "" {
				subject = person[role]
			}
			w := serviceRequest(apis[op.API], fixture{method: op.Method, path: path, subject: subject, roles: role})
			var answer any
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil {
				t.Errorf("%s at %s: %d %s", name, path, w.Code, w.Body)
				continue
			}
			want := strings.Fields(allowed[name])
			if op.ID == "accounts.me" {
				want = []string{"user.email"}
			}
			delete(allowed, name)
			found := map[string]bool{}
			collect(found, "", answer)
			if got := slices.Sorted(maps.Keys(found)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
				t.Errorf("%s reads %v, want %v", name, got, want)
			}
		}
	}
	for name := range allowed {
		t.Errorf("%s: no such operation and role", name)
	}
}
