// A report's window includes its last day: the order placed today counts in
// the default window and in today's own, not in one that ends yesterday.

package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestReportsIncludeTheLastDay(t *testing.T) {
	t.Parallel()
	_, orders := newCommerce(t)
	server := httptest.NewServer(orders)
	t.Cleanup(server.Close)
	reports := newService(t, Config{Name: "reports", Keys: reportsKeys(orders), OrdersURL: server.URL})
	if w := testCheckout(orders, checkoutBody); w.Code != http.StatusCreated {
		t.Fatalf("checkout: %d %s", w.Code, w.Body)
	}
	// The order's own day, so that a run across midnight reads the same one.
	_, order := orderDetail(t, orders)
	today := order.CreatedAt.UTC().Format(time.DateOnly)
	yesterday := order.CreatedAt.UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	windows := []struct {
		query string
		holds int
	}{
		{"", 1},
		{"?from=" + today + "&to=" + today, 1},
		{"?to=" + yesterday, 0},
	}
	count := func(query string) int {
		w := serviceRequest(reports, fixture{method: http.MethodGet, path: "/reports/summary" + query, subject: "ops-01", roles: "OPERATIONS"})
		var summary reportCount
		if err := json.Unmarshal(w.Body.Bytes(), &summary); err != nil || w.Code != http.StatusOK {
			t.Fatalf("summary%s: %d %s", query, w.Code, w.Body)
		}
		return summary.Orders
	}
	live := make([]int, len(windows))
	for i, window := range windows {
		live[i] = count(window.query)
	}
	// Reports leave out a cancelled order, so the difference is this order.
	if w := orderAction(orders, "cancel", "cust-003", "CUSTOMER"); w.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	for i, window := range windows {
		if held := live[i] - count(window.query); held != window.holds {
			t.Errorf("summary%s holds today's order %d times, want %d", window.query, held, window.holds)
		}
	}
}
