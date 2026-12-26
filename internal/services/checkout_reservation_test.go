// Orders charges for what it ordered: a reservation answer whose lines do
// not match the checkout's items is refused and released, and the charge is
// computed from the priced lines, never taken from the answer's subtotal. A
// customer who named a total is never charged another one.

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// tamperedInventory is a real Inventory whose reservation answers pass
// through change; it counts the releases asked of it.
func tamperedInventory(t *testing.T, secrets secretSet, change func(*reservationResult)) (string, *atomic.Int32) {
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	var releases atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			releases.Add(1)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/internal/reservations" {
			inventory.ServeHTTP(w, r)
			return
		}
		recorded := httptest.NewRecorder()
		inventory.ServeHTTP(recorded, r)
		var reserved reservationResult
		if recorded.Code != http.StatusOK || json.Unmarshal(recorded.Body.Bytes(), &reserved) != nil {
			t.Errorf("reservation: %d %s", recorded.Code, recorded.Body)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		change(&reserved)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(reserved); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL, &releases
}

func TestCheckoutRefusesAMismatchedReservation(t *testing.T) {
	for name, change := range map[string]func(*reservationResult){
		"another quantity": func(r *reservationResult) { r.Items[0].Quantity = 1 },
		"another item":     func(r *reservationResult) { r.Items[0].Item = "ITM-502" },
		"negative price":   func(r *reservationResult) { r.Items[0].UnitPrice = -r.Items[0].UnitPrice },
		"price past bound": func(r *reservationResult) { r.Items[0].UnitPrice = maxPrice + 1 },
	} {
		secrets := newSecrets()
		url, releases := tamperedInventory(t, secrets, change)
		service := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: url})
		w := serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "mismatch-checkout-01"})
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inventory_unavailable") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if releases.Load() == 0 {
			t.Errorf("%s: the mismatched reservation was not released", name)
		}
		w = serviceRequest(service, fixture{method: "GET", path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
		if !strings.Contains(w.Body.String(), `"balance_sen":10000`) {
			t.Errorf("%s: wallet after a refused checkout: %s", name, w.Body)
		}
	}
}

func TestCheckoutChargesThePricedLines(t *testing.T) {
	secrets := newSecrets()
	url, _ := tamperedInventory(t, secrets, func(r *reservationResult) { r.Subtotal = 1 })
	service := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: url})
	w := serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "priced-checkout-001"})
	var created struct {
		Order Order `json:"order"`
	}
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &created) != nil {
		t.Fatalf("checkout: %d %s", w.Code, w.Body)
	}
	line := created.Order.Items[0]
	if want := int64(line.Quantity) * line.UnitPrice; created.Order.Subtotal != want || created.Order.Total != want+created.Order.DeliveryFee {
		t.Fatalf("charged subtotal %d, total %d for %d x %d", created.Order.Subtotal, created.Order.Total, line.Quantity, line.UnitPrice)
	}
}

// withTotal is a checkout body that names the total its customer agreed to.
func withTotal(body string, total int64) string {
	return fmt.Sprintf(`%s,"total_sen":%d}`, strings.TrimSuffix(body, "}"), total)
}

// changedTotal fails t unless w refuses a total, and returns the new one.
func changedTotal(t *testing.T, w *httptest.ResponseRecorder) int64 {
	t.Helper()
	var refusal struct {
		Error string `json:"error"`
		Field string `json:"field"`
		Total int64  `json:"total_sen"`
	}
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &refusal) != nil || refusal.Error != "price_changed" || refusal.Field != "total_sen" {
		t.Fatalf("checkout with another total: %d %s", w.Code, w.Body)
	}
	return refusal.Total
}

// TestCheckoutKeepsTheAgreedTotal changes a price between the page and the
// checkout: nothing is charged or held, the key keeps the refusal, and the new
// total places the order.
func TestCheckoutKeepsTheAgreedTotal(t *testing.T) {
	t.Parallel()
	inventory, orders := newCommerce(t)
	const agreed, now = 5380, 5580
	place := func(total int64, key string) *httptest.ResponseRecorder {
		return serviceRequest(orders, fixture{method: http.MethodPost, path: "/orders", body: withTotal(checkoutBody, total), subject: "cust-003", roles: "CUSTOMER", key: key})
	}
	unchanged := func(balance string, reserved string) {
		t.Helper()
		if w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"}); !strings.Contains(w.Body.String(), balance) {
			t.Errorf("wallet: %s, want %s", w.Body, balance)
		}
		if w := serviceRequest(inventory, fixture{method: http.MethodGet, path: "/inventory/stock/ITM-501", subject: "ops-01", roles: "OPERATIONS"}); !strings.Contains(w.Body.String(), reserved) {
			t.Errorf("stock: %s, want %s", w.Body, reserved)
		}
	}
	if w := serviceRequest(inventory, fixture{method: http.MethodPatch, path: "/inventory/items/ITM-501", body: `{"price_sen":2790}`, subject: "merchant-005", roles: "MERCHANT"}); w.Code != http.StatusOK {
		t.Fatalf("new price: %d %s", w.Code, w.Body)
	}
	refused := place(agreed, "agreed-total-key-01")
	if total := changedTotal(t, refused); total != now {
		t.Errorf("the refusal names %d sen, want %d", total, now)
	}
	unchanged(`"balance_sen":10000`, `"reserved":0`)
	if again := place(agreed, "agreed-total-key-01"); again.Code != refused.Code || again.Body.String() != refused.Body.String() {
		t.Errorf("the same key answered %d %s, then %d %s", refused.Code, refused.Body, again.Code, again.Body)
	}
	if w := place(now, "agreed-total-key-02"); w.Code != http.StatusCreated {
		t.Fatalf("checkout with the new total: %d %s", w.Code, w.Body)
	}
	unchanged(`"balance_sen":4420`, `"reserved":2`)
}

// Two pages both show the free first Mart delivery; the second to be placed
// is asked again, not charged the fee it never showed.
func TestSecondFreeDeliveryIsAskedAgain(t *testing.T) {
	t.Parallel()
	_, orders := newCommerce(t)
	const agreed = 5380
	body := withTotal(strings.Replace(checkoutBody, `"wallet"`, `"cash"`, 1), agreed)
	if w := testCheckout(orders, body); w.Code != http.StatusCreated {
		t.Fatalf("first checkout: %d %s", w.Code, w.Body)
	}
	if total := changedTotal(t, testCheckout(orders, body)); total <= agreed {
		t.Errorf("the refusal names %d sen, want the delivery fee on top of %d", total, agreed)
	}
}

func TestTotalOutsideItsBoundsIsInvalid(t *testing.T) {
	t.Parallel()
	_, orders := newCommerce(t)
	for total, want := range map[int64]string{0: "invalid_request", 1: "price_changed", maxTotal: "price_changed", maxTotal + 1: "invalid_request"} {
		if w := testCheckout(orders, withTotal(checkoutBody, total)); !strings.Contains(w.Body.String(), want) {
			t.Errorf("total %d: %d %s, want %s", total, w.Code, w.Body, want)
		}
	}
}
