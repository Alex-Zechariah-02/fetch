// Concurrent changes: reservation compensation, two checkouts or rider
// claims at once, and a cancel racing an accept, each with its interleaving
// forced.

package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestReservationTimeoutCompensation(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	released := make(chan struct{}, 1)
	var refuseRelease, prompt atomic.Bool
	refuseRelease.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Service-Key") != string(secrets.caller("orders")) || r.Header.Get("Authorization") != "" {
			t.Error("internal identity was not the Orders key")
		}
		if r.Method == http.MethodDelete && refuseRelease.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/internal/reservations" && !prompt.Load() {
			// Apply a real reservation, then withhold its acknowledgement until
			// Orders gives up on the call.
			recorder := httptest.NewRecorder()
			inventory.ServeHTTP(recorder, r)
			if recorder.Code != http.StatusOK {
				t.Errorf("reservation: %d %s", recorder.Code, recorder.Body)
				return
			}
			<-r.Context().Done()
			return
		}
		inventory.ServeHTTP(w, r)
		if r.Method == http.MethodDelete {
			select {
			case released <- struct{}{}:
			default:
			}
		}
	}))
	defer server.Close()
	orderService := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
	w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "checkout-timeout-01"})
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inventory_unavailable") {
		t.Fatalf("timeout: %d %s", w.Code, w.Body)
	}
	data, ok := orderService.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", orderService.data)
	}
	if len(data.list) != len(seedOrders()) || data.wallets["cust-003"] != 10000 {
		t.Fatal("uncertain reservation created or charged an order")
	}
	refuseRelease.Store(false)
	if body := awaitReleased(t, inventory, released); !strings.Contains(body, `"reserved":0`) {
		t.Fatalf("orphan reservation survived recovery: %s", body)
	}
	w = serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "checkout-timeout-01"})
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed checkout identity unexpectedly re-applied: %d %s", w.Code, w.Body)
	}
	// Once Inventory answers in time, the same checkout key places the order:
	// the released reservations of the failed attempts do not block it.
	prompt.Store(true)
	w = serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "checkout-timeout-01"})
	if w.Code != http.StatusCreated {
		t.Fatalf("retry after failed attempts: %d %s", w.Code, w.Body)
	}
}

// together runs each call in its own goroutine, all released at once, and
// waits for them.
func together(calls ...func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, call := range calls {
		wg.Go(func() {
			<-start
			call()
		})
	}
	close(start)
	wg.Wait()
}

// overlapped is newCommerce whose Inventory holds each reservation until n
// have arrived, so n checkouts all reserve before any reads the wallet.
func overlapped(t *testing.T, n int) (*Service, *Service) {
	t.Helper()
	secrets := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	var arrived atomic.Int32
	all := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/internal/reservations" {
			if arrived.Add(1) == int32(n) {
				close(all)
			}
			select {
			case <-all:
			case <-time.After(5 * time.Second):
				t.Error("the reservations did not overlap")
			}
		}
		inventory.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return inventory, newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
}

func TestConcurrentWalletAndRiderClaims(t *testing.T) {
	for _, wallet := range []bool{true, false} {
		t.Run(map[bool]string{true: "wallet", false: "rider"}[wallet], func(t *testing.T) {
			inventory, orders := overlapped(t, 2)
			statuses := make([]int, 2)
			claim := func(i int) func() {
				return func() {
					if wallet {
						statuses[i] = serviceRequest(orders, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: []string{"parallel-wallet-first", "parallel-wallet-second"}[i]}).Code
					} else {
						statuses[i] = serviceRequest(orders, fixture{method: "POST", path: "/orders/pickup/ORD-1004", subject: []string{"rider-01", "rider-02"}[i], roles: "RIDER"}).Code
					}
				}
			}
			together(claim(0), claim(1))
			success := http.StatusOK
			if wallet {
				success = http.StatusCreated
			}
			wins, conflicts := 0, 0
			for _, code := range statuses {
				if code == success {
					wins++
				} else if code == http.StatusConflict {
					conflicts++
				} else {
					t.Errorf("unexpected status %d", code)
				}
			}
			if wins != 1 || conflicts != 1 {
				t.Fatalf("non-atomic changes: %v", statuses)
			}
			if wallet {
				w := serviceRequest(inventory, fixture{method: "GET", path: "/inventory/stock/ITM-501", subject: "ops-01", roles: "OPERATIONS"})
				if !strings.Contains(w.Body.String(), `"reserved":2`) {
					t.Fatalf("losing purchase retained stock: %s", w.Body)
				}
			}
		})
	}
}

func TestCancelAcceptRace(t *testing.T) {
	for i := range 15 {
		secrets := newSecrets()
		inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
		// The stand-in Inventory holds each release until answer closes.
		calls := make(chan string, 4)
		answer := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key, found := strings.CutPrefix(r.URL.Path, reservationPrefix)
			if r.Method == http.MethodDelete && found {
				calls <- key
				select {
				case <-answer:
				case <-r.Context().Done():
					return
				}
			}
			inventory.ServeHTTP(w, r)
		}))
		t.Cleanup(server.Close)
		orderService := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
		w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER"})
		if w.Code != http.StatusCreated {
			t.Fatalf("race order checkout: %d %s", w.Code, w.Body)
		}
		want := orderCancelled
		if i%2 == 0 {
			// The cancel commits while the stand-in holds its release, so the
			// accept lands in the gap and must meet the cancelled order.
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- serviceRequest(orderService, fixture{method: "POST", path: "/orders/cancel/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
			}()
			select {
			case <-calls:
			case <-time.After(5 * time.Second):
				t.Fatal("the cancellation never called Inventory")
			}
			if w := serviceRequest(orderService, fixture{method: "POST", path: "/orders/accept/ORD-1005", subject: "merchant-005", roles: "MERCHANT"}); w.Code != http.StatusConflict {
				t.Fatalf("accept in the cancellation's gap: %d %s", w.Code, w.Body)
			}
			close(answer)
			select {
			case w = <-answered:
			case <-time.After(5 * time.Second):
				t.Fatal("the cancellation never answered")
			}
			if w.Code != http.StatusOK {
				t.Fatalf("released cancellation: %d %s", w.Code, w.Body)
			}
		} else {
			if w := serviceRequest(orderService, fixture{method: "POST", path: "/orders/accept/ORD-1005", subject: "merchant-005", roles: "MERCHANT"}); w.Code != http.StatusOK {
				t.Fatalf("accept first: %d %s", w.Code, w.Body)
			}
			if w := serviceRequest(orderService, fixture{method: "POST", path: "/orders/cancel/ORD-1005", subject: "cust-003", roles: "CUSTOMER"}); w.Code != http.StatusConflict {
				t.Fatalf("cancel after the accept: %d %s", w.Code, w.Body)
			}
			want = orderAccepted
		}
		w = serviceRequest(orderService, fixture{method: "GET", path: "/orders/detail/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
		var detail struct {
			Order Order `json:"order"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &detail) != nil {
			t.Fatalf("race order detail: %d %s", w.Code, w.Body)
		}
		w = serviceRequest(orderService, fixture{method: "GET", path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
		var wallet struct {
			Balance int64 `json:"balance_sen"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &wallet) != nil {
			t.Fatalf("race wallet: %d %s", w.Code, w.Body)
		}
		balance := int64(walletSeed)
		if want == orderAccepted {
			balance -= detail.Order.Total
		}
		if detail.Order.Status != want || wallet.Balance != balance {
			t.Fatalf("cancel/accept race: status %q want %q, balance %d want %d", detail.Order.Status, want, wallet.Balance, balance)
		}
	}
}
