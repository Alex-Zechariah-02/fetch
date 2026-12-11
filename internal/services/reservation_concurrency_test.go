// Concurrent reservations and checkouts: one reservation of the last stock
// wins, a release returns it, and a replayed checkout places one order, one
// reservation and one debit, as the stock, orders and receipts show.

package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// receiptsOf counts s's receipts with target path, by status.
func receiptsOf(s *Service, path string) map[int]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	by := map[int]int{}
	receipts, _ := s.kept()
	for _, receipt := range receipts {
		if receipt.Target == path {
			by[receipt.Status]++
		}
	}
	return by
}

const testOwner = "0123456789abcdef0123456789abcdef"

func reserveRequest(s *Service, method, path, body, key string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Service-Key", string(s.callers["orders"]))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Idempotency-Key", key)
	r.Header.Set(ownerHeader, testOwner)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestReservationConcurrencyAndLatePrepare(t *testing.T) {
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	d := inventoryData(t, s)
	body := `{"merchant":"MER-005","items":[{"item":"ITM-502","quantity":4},{"item":"ITM-502","quantity":4}]}`
	statuses := make([]int, 2)
	reserve := func(i int) func() {
		return func() {
			statuses[i] = reserveRequest(s, "POST", "/internal/reservations", body, fmt.Sprintf("reservation-race-%d", i)).Code
		}
	}
	together(reserve(0), reserve(1))
	if !(statuses[0] == http.StatusOK && statuses[1] == http.StatusConflict || statuses[0] == http.StatusConflict && statuses[1] == http.StatusOK) {
		t.Fatalf("oversell or duplicate-line undercount: %v", statuses)
	}
	if d.item("ITM-502").Reserved != 8 {
		t.Fatal("duplicate lines did not reserve their total quantity")
	}
	if got := receiptsOf(s, "/internal/reservations"); got[http.StatusOK] != 1 || got[http.StatusConflict] != 1 {
		t.Fatalf("reservation receipts %v, want one 200 and one 409", got)
	}
	winner := fmt.Sprintf("reservation-race-%d", map[bool]int{true: 0, false: 1}[statuses[0] == http.StatusOK])
	if w := reserveRequest(s, "DELETE", "/internal/reservations/"+winner, "", winner); w.Code != http.StatusOK || d.item("ITM-502").Reserved != 0 {
		t.Fatalf("release of the winner: %d, %d still reserved", w.Code, d.item("ITM-502").Reserved)
	}
	key := "reservation-late-prepare"
	if w := reserveRequest(s, "DELETE", "/internal/reservations/"+key, "", key); w.Code != http.StatusOK {
		t.Fatalf("release before prepare: %d", w.Code)
	}
	if w := reserveRequest(s, "POST", "/internal/reservations", body, key); w.Code != http.StatusConflict {
		t.Fatalf("late prepare survived the release tombstone: %d", w.Code)
	}
}

func TestConcurrentCheckoutReplayAndScope(t *testing.T) {
	stockService, orderService := newCommerce(t)
	stock := inventoryData(t, stockService)
	ordersData, ok := orderService.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", orderService.data)
	}
	responses := make([]*httptest.ResponseRecorder, 6)
	calls := make([]func(), len(responses))
	for i := range calls {
		calls[i] = func() {
			responses[i] = serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "concurrent-same-checkout"})
		}
	}
	together(calls...)
	for _, response := range responses {
		if response.Code != http.StatusCreated || response.Body.String() != responses[0].Body.String() {
			t.Fatal("concurrent checkout did not replay the frozen first result")
		}
	}
	if stock.item("ITM-501").Reserved != 2 || ordersData.wallets["cust-003"] != 4620 {
		t.Fatal("replay duplicated stock or wallet effects")
	}
	seeded := len(seedOrders())
	if placed := len(ordersData.list) - seeded; placed != 1 {
		t.Fatalf("six replays placed %d orders", placed)
	}
	if got := receiptsOf(stockService, "/internal/reservations"); got[http.StatusOK] != 1 || len(got) != 1 {
		t.Fatalf("Inventory reservation receipts %v, want one 200", got)
	}
	if got := receiptsOf(orderService, "/orders"); got[http.StatusCreated] != 6 || len(got) != 1 {
		t.Fatalf("checkout receipts %v, want six 201", got)
	}
	// Another account has an independent checkout identity even with the same key.
	body := strings.Replace(checkoutBody, `"wallet"`, `"cash"`, 1)
	if w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: body, subject: "cust-001", roles: "CUSTOMER", key: "concurrent-same-checkout"}); w.Code != http.StatusCreated {
		t.Fatalf("checkout key was shared between accounts: %d", w.Code)
	}
	if placed := len(ordersData.list) - seeded; placed != 2 || stock.item("ITM-501").Reserved != 4 {
		t.Fatalf("the other account's checkout placed %d orders in all, %d reserved", placed, stock.item("ITM-501").Reserved)
	}
}
