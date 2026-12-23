// The order life cycle's single definition: the status table and its steps,
// and the wallet payment an ended order returns.

package services

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOrderStatusTable(t *testing.T) {
	t.Parallel()
	steps := orderSteps()
	table := statusTable()
	for _, row := range table {
		leaves := 0
		for _, step := range steps {
			if step.from == row.name {
				leaves++
			}
		}
		if row.live && leaves == 0 {
			t.Errorf("live status %q has no step leaving it", row.name)
		}
		if !row.live && leaves != 0 {
			t.Errorf("ended status %q has %d steps leaving it", row.name, leaves)
		}
	}
	names := map[string]bool{}
	for _, row := range table {
		names[row.name] = true
	}
	for _, step := range steps {
		if !names[step.from] {
			t.Errorf("step %q leaves %q, no status of the table", step.action, step.from)
		}
	}
	reached := map[string]bool{orderPlaced: true}
	for grown := true; grown; {
		grown = false
		for _, step := range steps {
			if reached[step.from] && !reached[step.to] {
				reached[step.to] = true
				grown = true
			}
		}
	}
	for _, row := range table {
		if !reached[row.name] {
			t.Errorf("no steps reach %q from %q", row.name, orderPlaced)
		}
	}
}

// walletOf is cust-003's wallet balance as the API reports it.
func walletOf(t *testing.T, orders *Service) string {
	t.Helper()
	w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK {
		t.Fatalf("wallet: %d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

// checkEnded asserts that ending the order returned the wallet to before,
// and that ending the same order a second time changes nothing.
func checkEnded(t *testing.T, orders *Service, before string, code int) {
	t.Helper()
	if after := walletOf(t, orders); after != before {
		t.Fatalf("the ended order left the wallet %s, want %s", after, before)
	}
	if w := orderAction(orders, "cancel", "cust-003", "CUSTOMER"); w.Code != code {
		t.Fatalf("a second cancel of the ended order: %d %s, want %d", w.Code, w.Body, code)
	}
	if after := walletOf(t, orders); after != before {
		t.Fatalf("a second end changed the wallet to %s, want %s", after, before)
	}
}

// carriedOrder places body's order and carries it to picked up.
func carriedOrder(t *testing.T, orders *Service, body string) {
	t.Helper()
	if w := testCheckout(orders, body); w.Code != http.StatusCreated {
		t.Fatalf("checkout: %d %s", w.Code, w.Body)
	}
	for _, action := range []string{"accept", "ready"} {
		if w := orderAction(orders, action, "merchant-005", "MERCHANT"); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
	}
	if w := orderAction(orders, "pickup", "rider-01", "RIDER"); w.Code != http.StatusOK {
		t.Fatalf("pickup: %d %s", w.Code, w.Body)
	}
}

func TestEndedOrderReturnsItsPayment(t *testing.T) {
	t.Parallel()
	for _, method := range payments() {
		body := strings.Replace(checkoutBody, `"payment":"wallet"`, `"payment":"`+method+`"`, 1)
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			t.Run("cancel", func(t *testing.T) {
				t.Parallel()
				_, orders := measuredCommerce(t)
				before := walletOf(t, orders)
				if w := testCheckout(orders, body); w.Code != http.StatusCreated {
					t.Fatalf("checkout: %d %s", w.Code, w.Body)
				}
				if w := orderAction(orders, "cancel", "cust-003", "CUSTOMER"); w.Code != http.StatusOK {
					t.Fatalf("cancel: %d %s", w.Code, w.Body)
				}
				checkEnded(t, orders, before, http.StatusConflict)
			})
			t.Run("retention", func(t *testing.T) {
				t.Parallel()
				_, orders := measuredCommerce(t)
				before := walletOf(t, orders)
				if w := testCheckout(orders, body); w.Code != http.StatusCreated {
					t.Fatalf("checkout: %d %s", w.Code, w.Body)
				}
				almostRetained(t, orders)
				if w := testCheckout(orders, cashCheckout); w.Code != http.StatusCreated {
					t.Fatalf("checkout triggering retention: %d %s", w.Code, w.Body)
				}
				awaitSettlement(t, orders)
				if w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/detail/ORD-1005", subject: "cust-003", roles: "CUSTOMER"}); w.Code != http.StatusNotFound {
					t.Fatalf("retention kept the ended order: %d %s", w.Code, w.Body)
				}
				checkEnded(t, orders, before, http.StatusNotFound)
			})
			t.Run("unanswered delivery", func(t *testing.T) {
				t.Parallel()
				secrets := newSecrets()
				stock := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory"), Measure: true})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.HasSuffix(r.URL.Path, "/commit") {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					stock.ServeHTTP(w, r)
				}))
				t.Cleanup(server.Close)
				orders := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL, Measure: true})
				before := walletOf(t, orders)
				carriedOrder(t, orders, body)
				if w := orderAction(orders, "deliver", "rider-01", "RIDER"); w.Code != http.StatusServiceUnavailable {
					t.Fatalf("delivery without an answer: %d %s", w.Code, w.Body)
				}
				almostRetained(t, orders)
				if w := testCheckout(orders, cashCheckout); w.Code != http.StatusCreated {
					t.Fatalf("checkout triggering retention: %d %s", w.Code, w.Body)
				}
				awaitSettlement(t, orders)
				w := serviceRequest(stock, fixture{method: http.MethodGet, path: "/inventory/stock/ITM-501", subject: "ops-01", roles: "OPERATIONS"})
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reserved":0`) {
					t.Fatalf("Inventory kept the released hold: %d %s", w.Code, w.Body)
				}
				if w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/detail/ORD-1005", subject: "cust-003", roles: "CUSTOMER"}); w.Code != http.StatusNotFound {
					t.Fatalf("retention kept the ended order: %d %s", w.Code, w.Body)
				}
				checkEnded(t, orders, before, http.StatusNotFound)
			})
		})
	}
}
