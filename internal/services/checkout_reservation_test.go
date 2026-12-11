// Orders charges for what it ordered: a reservation answer whose lines do
// not match the checkout's items is refused and released, and the charge is
// computed from the priced lines, never taken from the answer's subtotal.

package services

import (
	"encoding/json"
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
