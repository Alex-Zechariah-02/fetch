// Restarted Inventory regressions exercise a release whose answer is lost
// across an Inventory replacement or the eviction of its record, and the held
// and known members it answers, and a delivery that finds Inventory without its
// reservation.

package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRestartedInventoryRefundsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		commit  bool
		lost    int
		balance string
		evict   bool
	}{
		{name: "lost-release-answer", lost: 1, balance: `"balance_sen":10000`},
		{name: "evicted-release-record", lost: 1, evict: true, balance: `"balance_sen":10000`},
		{name: "lost-retry-answer", lost: 2, balance: `"balance_sen":10000`},
		{name: "consumed", commit: true, balance: `"balance_sen":4620`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			secrets := newSecrets()
			config := Config{Name: "inventory", Keys: secrets.keys("inventory"), Measure: true}
			var stock atomic.Pointer[Service]
			stock.Store(newService(t, config))
			var replacement *Service
			if tc.lost > 0 {
				replacement = newService(t, config)
			}
			var deletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				current := stock.Load()
				if strings.HasSuffix(r.URL.Path, "/commit") {
					if tc.commit {
						committed := httptest.NewRecorder()
						current.ServeHTTP(committed, r)
						if committed.Code != http.StatusOK {
							t.Errorf("commit before reply failure: %d %s", committed.Code, committed.Body)
						}
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if r.Method != http.MethodDelete || !strings.HasPrefix(r.URL.Path, "/internal/reservations/") {
					current.ServeHTTP(w, r)
					return
				}
				released := httptest.NewRecorder()
				current.ServeHTTP(released, r)
				answers := deletes.Add(1)
				if answers <= int32(tc.lost) {
					switch {
					case tc.evict:
						evictRecord(t, current, strings.TrimPrefix(r.URL.Path, "/internal/reservations/"))
					case answers == 1:
						stock.Store(replacement)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(released.Code)
				if _, err := released.Body.WriteTo(w); err != nil {
					t.Errorf("Inventory release reply: %v", err)
				}
			}))
			t.Cleanup(server.Close)
			orders := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL, Measure: true})
			pickedUp(t, orders)
			if w := orderAction(orders, "deliver", "rider-01", "RIDER"); w.Code != http.StatusServiceUnavailable {
				t.Fatalf("delivery with an unknown outcome: %d %s", w.Code, w.Body)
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

// evictRecord fills stock's key memory until it forgets key's release record,
// with the memory's bounds lowered to one key of any age.
func evictRecord(t *testing.T, stock *Service, key string) {
	d, ok := stock.data.(*inventory)
	if !ok {
		t.Errorf("inventory data is %T", stock.data)
		return
	}
	stock.locked(func() { d.recent.limit, d.recent.life = 1, 0 })
	if w := ownerRequest(stock, http.MethodDelete, "/internal/reservations/release-filler-01", "", "", ""); w.Code != http.StatusOK {
		t.Errorf("filling the key memory: %d %s", w.Code, w.Body)
	}
	stock.locked(func() {
		if _, found := d.reservations[key]; found {
			t.Error("the key memory still holds the release record")
		}
	})
}

func TestReleaseAnswersKnown(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	release := func(key string) (held, known bool) {
		w := ownerRequest(s, http.MethodDelete, "/internal/reservations/"+key, "", "", "")
		var answer struct {
			Held  bool `json:"held"`
			Known bool `json:"known"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil {
			t.Fatalf("release %s: %d %s", key, w.Code, w.Body)
		}
		return answer.Held, answer.Known
	}
	for i := range 2 {
		held, known := release("release-known-01")
		if held || known {
			t.Fatalf("unknown release %d: held %t, known %t", i, held, known)
		}
	}
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	if w := ownerRequest(s, http.MethodPost, "/internal/reservations", body, "release-known-02", firstOwner); w.Code != http.StatusOK {
		t.Fatalf("reservation: %d %s", w.Code, w.Body)
	}
	for i := range 2 {
		held, known := release("release-known-02")
		if !held || !known {
			t.Fatalf("held release %d: held %t, known %t", i, held, known)
		}
	}
}

// A rider delivers an order whose reservation Inventory lost: the delivery is
// recorded once, and the customer who has the goods keeps the charge.
func TestDeliveryOutlivesItsReservation(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]struct {
		uncertain bool // the stock commit took effect and its answer was lost
		reset     bool // Inventory was reset alone, not restarted
	}{
		"restarted":         {},
		"reset":             {reset: true},
		"restarted, unsure": {uncertain: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			secrets := newSecrets()
			config := Config{Name: "inventory", Keys: secrets.keys("inventory")}
			var stock atomic.Pointer[Service]
			stock.Store(newService(t, config))
			replacement := newService(t, config)
			var cut atomic.Bool
			cut.Store(lose.uncertain)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/commit") && cut.Swap(false) {
					committed := httptest.NewRecorder()
					stock.Load().ServeHTTP(committed, r)
					if committed.Code != http.StatusOK {
						t.Errorf("commit before reply failure: %d %s", committed.Code, committed.Body)
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				stock.Load().ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			shop := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
			pickedUp(t, shop)
			if lose.uncertain {
				if w := orderAction(shop, "deliver", "rider-01", "RIDER"); w.Code != http.StatusServiceUnavailable {
					t.Fatalf("delivery with an unknown outcome: %d %s", w.Code, w.Body)
				}
			}
			if !lose.reset {
				stock.Store(replacement)
			} else if w := controlAnswer(stock.Load(), http.MethodPost, "/reset"); w.Code != http.StatusOK {
				t.Fatalf("Inventory reset: %d %s", w.Code, w.Body)
			}
			if w := orderAction(shop, "deliver", "rider-01", "RIDER"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"delivered"`) {
				t.Fatalf("delivery without a reservation: %d %s", w.Code, w.Body)
			}
			if w := orderAction(shop, "deliver", "rider-01", "RIDER"); w.Code != http.StatusConflict {
				t.Errorf("second delivery: %d %s", w.Code, w.Body)
			}
			if w := serviceRequest(shop, fixture{method: http.MethodGet, path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"}); !strings.Contains(w.Body.String(), `"balance_sen":4620`) {
				t.Errorf("wallet after the delivery: %s", w.Body)
			}
			d, ok := shop.data.(*orders)
			if !ok {
				t.Fatalf("orders data is %T", shop.data)
			}
			shop.locked(func() {
				if len(d.refunds) != 0 {
					t.Errorf("%d refunds still wait for a delivered order", len(d.refunds))
				}
			})
		})
	}
}
