// The paged answers of the Fetch services: each list's pages, followed
// through its next cursor, join to the whole list; the order lists answer
// only their contract members; /orders serves every subject the gateway
// lets through.

package services

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// pageCase is one paged list: its service, path and items member, and the
// caller the gateway would let through, or the calling service's key.
type pageCase struct {
	service *Service
	path    string
	member  string
	subject string
	roles   string
	key     []byte
}

// ask sends GET path?query to the list's service.
func (tc pageCase) ask(query string) *httptest.ResponseRecorder {
	if tc.key != nil {
		r := httptest.NewRequest(http.MethodGet, tc.path+"?"+query, nil)
		r.Header.Set("X-Service-Key", string(tc.key))
		w := httptest.NewRecorder()
		tc.service.ServeHTTP(w, r)
		return w
	}
	return serviceRequest(tc.service, fixture{method: http.MethodGet, path: tc.path + "?" + query, subject: tc.subject, roles: tc.roles})
}

// listed reads one page: the IDs in its items member and its next cursor.
func (tc pageCase) listed(t *testing.T, query string) ([]string, string) {
	t.Helper()
	w := tc.ask(query)
	body := map[string]json.RawMessage{}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("%s?%s: %d %s", tc.path, query, w.Code, w.Body)
	}
	items := []struct {
		ID string `json:"id"`
	}{}
	if json.Unmarshal(body[tc.member], &items) != nil {
		t.Fatalf("%s?%s: no %s member in %s", tc.path, query, tc.member, w.Body)
	}
	next := ""
	if body["next"] != nil && json.Unmarshal(body["next"], &next) != nil {
		t.Fatalf("%s?%s: a bad next cursor in %s", tc.path, query, w.Body)
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids, next
}

// follow joins the list's pages of size n by following the next cursor.
func (tc pageCase) follow(t *testing.T, n int) []string {
	t.Helper()
	ids := []string{}
	seen := map[string]bool{}
	after := ""
	for pages := 0; ; pages++ {
		if pages > 1000 {
			t.Fatalf("%s: more than 1000 pages of %d", tc.path, n)
		}
		items, next := tc.listed(t, fmt.Sprintf("limit=%d%s", n, after))
		ids = append(ids, items...)
		if next == "" {
			return ids
		}
		if seen[next] {
			t.Fatalf("%s: the cursor %q came twice", tc.path, next)
		}
		seen[next] = true
		after = "&after=" + next
	}
}

// readyOrders places count orders that stand ready for a rider, through
// checkout and the merchant's transitions.
func readyOrders(t *testing.T, s *Service, count int) {
	t.Helper()
	body := strings.Replace(checkoutBody, `"wallet"`, `"cash"`, 1)
	for range count {
		w := serviceRequest(s, fixture{method: http.MethodPost, path: "/orders", body: body, subject: "cust-003", roles: "CUSTOMER"})
		var created struct {
			Order Order `json:"order"`
		}
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &created) != nil {
			t.Fatalf("checkout: %d %s", w.Code, w.Body)
		}
		for _, action := range []string{"accept", "ready"} {
			if w := serviceRequest(s, fixture{method: http.MethodPost, path: "/orders/" + action + "/" + created.Order.ID, subject: "merchant-005", roles: "MERCHANT"}); w.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", action, created.Order.ID, w.Code, w.Body)
			}
		}
	}
}

// Each paged list: its pages of two join through next to the whole list, a
// page as large as the list it serves ends it, and an unknown cursor is 400.
func TestPagesFollowTheirCursor(t *testing.T) {
	t.Parallel()
	inventory, orders := newCommerce(t)
	support := newService(t, Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders})
	readyOrders(t, orders, 2)
	for i := range 3 {
		body := fmt.Sprintf(`{"subject":"Question %d","message":"Hello"}`, i)
		if w := serviceRequest(support, fixture{method: http.MethodPost, path: "/support/tickets", body: body, subject: "cust-001", roles: "CUSTOMER"}); w.Code != http.StatusCreated {
			t.Fatalf("ticket %d: %d %s", i, w.Code, w.Body)
		}
	}
	for _, tc := range []pageCase{
		{orders, "/orders", "items", "support-01", "SUPPORT", nil},
		{orders, "/orders/mine", "items", "cust-001", "CUSTOMER", nil},
		{orders, "/orders/merchant", "items", "merchant-001", "MERCHANT", nil},
		{orders, "/internal/orders", "items", "", "", orders.callers["reports"]},
		{orders, "/orders/jobs", "available", "rider-01", "RIDER", nil},
		{support, "/support/queue", "items", "support-01", "SUPPORT", nil},
		{support, "/support/mine", "items", "cust-001", "CUSTOMER", nil},
		{inventory, "/inventory/merchants", "items", "", "", nil},
	} {
		whole := tc.follow(t, maxPage)
		if len(whole) < 3 {
			t.Fatalf("%s: %d items, want at least 3", tc.path, len(whole))
		}
		if joined := tc.follow(t, 2); !slices.Equal(joined, whole) {
			t.Errorf("%s: pages of 2 joined to %d items, want the whole list of %d", tc.path, len(joined), len(whole))
		}
		take := min(len(whole), maxPage)
		after := ""
		if len(whole) > take {
			after = "&after=" + whole[len(whole)-take-1]
		}
		items, next := tc.listed(t, fmt.Sprintf("limit=%d%s", take, after))
		if next != "" || !slices.Equal(items, whole[len(whole)-take:]) {
			t.Errorf("%s: a page of %d after %q gave %v and next %q, want %v and no next", tc.path, take, after, items, next, whole[len(whole)-take:])
		}
		if w := tc.ask("limit=2&after=ORD-0000"); w.Code != http.StatusBadRequest {
			t.Errorf("%s: an unknown cursor: %d %s", tc.path, w.Code, w.Body)
		}
	}
}

// Each order list answers only the contract's members: items and next on a
// page that has one; /internal/orders carries its epoch too.
func TestOrderListsKeepTheirMembers(t *testing.T) {
	t.Parallel()
	_, orders := newCommerce(t)
	for _, tc := range []pageCase{
		{orders, "/orders", "items", "support-01", "SUPPORT", nil},
		{orders, "/orders/mine", "items", "cust-001", "CUSTOMER", nil},
		{orders, "/orders/merchant", "items", "merchant-001", "MERCHANT", nil},
		{orders, "/internal/orders", "items", "", "", orders.callers["reports"]},
	} {
		w := tc.ask("limit=2")
		body := map[string]json.RawMessage{}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body)
		}
		if body["next"] == nil {
			t.Fatalf("%s: a page of 2 ended the list: %s", tc.path, w.Body)
		}
		want := []string{"items", "next"}
		if tc.path == "/internal/orders" {
			want = []string{"epoch", "items", "next"}
		}
		if members := slices.Sorted(maps.Keys(body)); !slices.Equal(members, want) {
			t.Errorf("%s: members %v, want %v", tc.path, members, want)
		}
	}
}

// /orders serves a request the gateway permitted whatever role it carries:
// a customer reads every order; a call without a subject is not found.
func TestOrderListServesAPermittedRole(t *testing.T) {
	t.Parallel()
	_, orders := newCommerce(t)
	w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders?limit=100", subject: "cust-001", roles: "CUSTOMER"})
	var page struct {
		Items []Order `json:"items"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
		t.Fatalf("/orders for a permitted customer: %d %s", w.Code, w.Body)
	}
	if !slices.ContainsFunc(page.Items, func(order Order) bool { return order.Customer == "cust-002" }) {
		t.Errorf("no order of cust-002 in the page: %s", w.Body)
	}
	if w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders", subject: "", roles: "CUSTOMER"}); w.Code != http.StatusNotFound {
		t.Errorf("an empty subject: %d %s", w.Code, w.Body)
	}
}
