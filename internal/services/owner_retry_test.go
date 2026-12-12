// An owner_replaced refusal while Inventory still names a former Orders
// owner is a retryable outage: the checkout answers inventory_unavailable
// and the key keeps no answer.

package services

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOwnerReplacedIsNotKept(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	var down atomic.Bool
	down.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			if _, err := w.Write([]byte(`{"error":"owner_replaced"}`)); err != nil {
				t.Error(err)
			}
			return
		}
		inventory.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	service := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
	w := serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "owner-replaced-key"})
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inventory_unavailable") {
		t.Fatalf("owner_replaced refusal: %d %s", w.Code, w.Body)
	}
	// The outage is not kept as the key's answer: a retry tries again.
	down.Store(false)
	w = serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "owner-replaced-key"})
	if w.Code != http.StatusCreated {
		t.Fatalf("an owner_replaced refusal was kept as the key's answer: %d %s", w.Code, w.Body)
	}
}
