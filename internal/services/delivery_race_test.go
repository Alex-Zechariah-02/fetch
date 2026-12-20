// Delivery regressions exercise a stock commit whose reply overlaps Orders
// resetting or expiring the order.

package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeliveryCommittedBeforeResetStillSucceeds(t *testing.T) {
	t.Parallel()
	testDeliveryRetirement(t, func(orders *Service) *httptest.ResponseRecorder {
		return controlAnswer(orders, http.MethodPost, "/reset")
	}, http.StatusOK)
}

func TestDeliveryCommittedBeforeRetentionStillSucceeds(t *testing.T) {
	t.Parallel()
	testDeliveryRetirement(t, func(orders *Service) *httptest.ResponseRecorder {
		return testCheckout(orders, cashCheckout)
	}, http.StatusCreated)
}

func testDeliveryRetirement(t *testing.T, retire func(*Service) *httptest.ResponseRecorder, want int) {
	t.Helper()
	secrets := newSecrets()
	stock := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory"), Measure: true})
	committed := make(chan struct{})
	reply := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/commit") {
			stock.ServeHTTP(w, r)
			return
		}
		recorded := httptest.NewRecorder()
		stock.ServeHTTP(recorded, r)
		if recorded.Code != http.StatusOK {
			t.Errorf("Inventory commit: %d %s", recorded.Code, recorded.Body)
		}
		close(committed)
		select {
		case <-reply:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(recorded.Code)
		if _, err := recorded.Body.WriteTo(w); err != nil {
			t.Errorf("Inventory commit reply: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	orders := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL, Measure: true})
	pickedUp(t, orders)
	almostRetained(t, orders)
	delivery := make(chan *httptest.ResponseRecorder, 1)
	go func() { delivery <- orderAction(orders, "deliver", "rider-01", "RIDER") }()
	select {
	case <-committed:
	case <-time.After(5 * time.Second):
		t.Fatal("Inventory never committed the stock")
	}
	retired := make(chan *httptest.ResponseRecorder, 1)
	go func() { retired <- retire(orders) }()
	var retirement *httptest.ResponseRecorder
	select {
	case retirement = <-retired:
	case <-time.After(500 * time.Millisecond):
		// Retirement can wait for the delivery reply to finish the order.
	}
	close(reply)
	if retirement == nil {
		retirement = <-retired
	}
	if retirement.Code != want {
		t.Fatalf("retirement: %d %s", retirement.Code, retirement.Body)
	}
	if w := <-delivery; w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"delivered"`) {
		t.Fatalf("Inventory consumed the stock but Orders lost the delivery to retirement: %d %s", w.Code, w.Body)
	}
	w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/detail/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusNotFound {
		t.Fatalf("retirement did not remove the completed order: %d %s", w.Code, w.Body)
	}
}

func TestRetentionSettlesUnknownWalletDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		commit  bool
		balance string
		forget  bool
		restart bool
	}{
		{name: "held", balance: `"balance_sen":10000`},
		{name: "consumed", commit: true, balance: `"balance_sen":4620`},
		{name: "forgotten", commit: true, forget: true, balance: `"balance_sen":4620`},
		{name: "restarted", commit: true, restart: true, balance: `"balance_sen":10000`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			secrets := newSecrets()
			config := Config{Name: "inventory", Keys: secrets.keys("inventory"), Measure: true}
			var stock atomic.Pointer[Service]
			stock.Store(newService(t, config))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				current := stock.Load()
				if !strings.HasSuffix(r.URL.Path, "/commit") {
					current.ServeHTTP(w, r)
					return
				}
				if tc.commit {
					committed := httptest.NewRecorder()
					current.ServeHTTP(committed, r)
					if committed.Code != http.StatusOK {
						t.Errorf("commit before reply failure: %d %s", committed.Code, committed.Body)
					}
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(server.Close)
			orders := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL, Measure: true})
			pickedUp(t, orders)
			if w := orderAction(orders, "deliver", "rider-01", "RIDER"); w.Code != http.StatusServiceUnavailable {
				t.Fatalf("delivery with an unknown outcome: %d %s", w.Code, w.Body)
			}
			if tc.forget {
				if w := controlAnswer(stock.Load(), http.MethodPost, "/reset"); w.Code != http.StatusOK {
					t.Fatalf("Inventory reset: %d %s", w.Code, w.Body)
				}
			}
			if tc.restart {
				stock.Store(newService(t, config))
			}
			almostRetained(t, orders)
			if w := testCheckout(orders, cashCheckout); w.Code != http.StatusCreated {
				t.Fatalf("checkout triggering retention: %d %s", w.Code, w.Body)
			}
			awaitSettlement(t, orders)
			w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), tc.balance) {
				t.Fatalf("expiry settled the wallet incorrectly after an unknown delivery: %d %s", w.Code, w.Body)
			}
		})
	}
}

func awaitSettlement(t *testing.T, orders *Service) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatal("expired order's reservation was never settled")
		case <-tick.C:
			var data struct {
				Pending *int `json:"pending_releases"`
			}
			if err := json.Unmarshal(mustState(t, orders).Data, &data); err != nil || data.Pending == nil {
				t.Fatalf("could not read pending releases: %v", err)
			}
			if *data.Pending == 0 {
				return
			}
		}
	}
}

func pickedUp(t *testing.T, orders *Service) {
	t.Helper()
	if w := testCheckout(orders, checkoutBody); w.Code != http.StatusCreated {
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

func orderAction(s *Service, action, subject, roles string) *httptest.ResponseRecorder {
	return serviceRequest(s, fixture{method: http.MethodPost, path: "/orders/" + action + "/ORD-1005", subject: subject, roles: roles})
}
