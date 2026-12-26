// A report's window includes its last day: the order placed today counts in
// the default window and in today's own, not in one that ends yesterday. Its
// pages come from one state of Orders, so a cancellation between them starts it again.

package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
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

// A sale cancelled after its page was read and one cancelled before its page
// was read never counted apart, so the report reads again and holds neither.
func TestReportReadsAgainAfterCancellation(t *testing.T) {
	t.Parallel()
	_, orders := newCommerce(t)
	place := func() string {
		w := testCheckout(orders, cashCheckout)
		var created struct {
			Order Order `json:"order"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || w.Code != http.StatusCreated {
			t.Fatalf("checkout: %d %s", w.Code, w.Body)
		}
		return created.Order.ID
	}
	cancel := func(id string) {
		w := serviceRequest(orders, fixture{method: http.MethodPost, path: "/orders/cancel/" + id, subject: "cust-003", roles: "CUSTOMER"})
		if w.Code != http.StatusOK {
			t.Errorf("cancel %s: %d %s", id, w.Code, w.Body)
		}
	}
	older := place()
	for range maxPage {
		place()
	}
	newer := place()
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		orders.ServeHTTP(w, r)
		once.Do(func() {
			cancel(newer)
			cancel(older)
		})
	}))
	t.Cleanup(server.Close)
	reports := newService(t, Config{Name: "reports", Keys: reportsKeys(orders), OrdersURL: server.URL})
	summary := func() string {
		w := serviceRequest(reports, fixture{method: http.MethodGet, path: "/reports/summary", subject: "ops-01", roles: "OPERATIONS"})
		if w.Code != http.StatusOK {
			t.Fatalf("summary: %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	across := summary()
	if after := summary(); across != after {
		t.Errorf("a report across two cancellations answered %s; after them it is %s", across, after)
	}
}
