// Checkout capacity regressions exercise admissions that overlap at Inventory
// and answers that cannot fit in the remaining key memory.

package services

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentCheckoutRespectsKeyCapacity(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	stock := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	var calls atomic.Int32
	entered := make(chan struct{})
	reply := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/internal/reservations" && calls.Add(1) == 4 {
			close(entered)
			select {
			case <-reply:
			case <-r.Context().Done():
				return
			}
		}
		stock.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	service := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
	data, ok := service.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", service.data)
	}
	data.recent.limit = 1
	checkout := func(body string, n int) *httptest.ResponseRecorder {
		return serviceRequest(service, fixture{method: "POST", path: "/orders", body: body, subject: "cust-003", roles: "CUSTOMER", key: fmt.Sprintf("checkout-capacity-%d", n)})
	}
	for n := range 3 {
		if w := checkout(cashCheckout, n); w.Code != http.StatusCreated {
			t.Fatalf("fill key memory: %d %s", w.Code, w.Body)
		}
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	tracked := strings.Replace(checkoutBody, `"wallet"`, `"cash"`, 1)
	go func() { first <- checkout(tracked, 3) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first checkout never reached Inventory")
	}
	second := checkout(tracked, 4)
	close(reply)
	placed, busy := 0, 0
	for _, w := range []*httptest.ResponseRecorder{<-first, second} {
		switch {
		case w.Code == http.StatusCreated:
			placed++
		case w.Code == http.StatusServiceUnavailable && strings.Contains(w.Body.String(), `"error":"checkout_busy"`):
			busy++
		}
	}
	if placed != 1 || busy != 1 {
		t.Fatalf("concurrent checkouts crossed the key capacity: %d created, %d busy, want one each", placed, busy)
	}
	w := serviceRequest(stock, fixture{method: "GET", path: "/inventory/stock/ITM-501", subject: "ops-01", roles: "OPERATIONS"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reserved":2`) {
		t.Fatalf("busy checkout left a stock hold: %d %s", w.Code, w.Body)
	}
}

func TestCheckoutAnswerFitsKeyByteBudget(t *testing.T) {
	t.Parallel()
	stock, service := newCommerce(t)
	data, ok := service.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", service.data)
	}
	data.recent.maxBytes = 128
	w := serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "checkout-byte-budget"})
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"error":"checkout_busy"`) {
		t.Fatalf("checkout stored an answer larger than the key memory: status %d, body length %d", w.Code, w.Body.Len())
	}
	w = serviceRequest(service, fixture{method: "GET", path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"balance_sen":10000`) {
		t.Fatalf("busy checkout charged the wallet: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(stock, fixture{method: "GET", path: "/inventory/stock/ITM-501", subject: "ops-01", roles: "OPERATIONS"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"reserved":0`) {
		t.Fatalf("busy checkout retained stock: %d %s", w.Code, w.Body)
	}
}
