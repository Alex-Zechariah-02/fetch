// Order retirement regressions exercise wallet balances and the Reports page
// generation across actual Orders retention.

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const cashCheckout = `{"merchant":"MER-001","items":[{"item":"ITM-001","quantity":1}],"address":{"line1":"Test Road","postcode":"59100","city":"Kuala Lumpur","state":"Wilayah Persekutuan Kuala Lumpur"},"payment":"cash"}`

func almostRetained(t *testing.T, s *Service) {
	t.Helper()
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	s.locked(func() {
		for len(d.list) < d.seeded+2*measureOrders-1 {
			id := fmt.Sprintf("ORD-%04d", d.next)
			d.index[id] = len(d.list)
			d.list = append(d.list, Order{ID: id, Status: "delivered"})
			d.next++
		}
	})
}

func measuredCommerce(t *testing.T) (*Service, *Service) {
	t.Helper()
	secrets := newSecrets()
	stock := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory"), Measure: true})
	server := httptest.NewServer(stock)
	t.Cleanup(server.Close)
	return stock, newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL, Measure: true})
}

func TestRetentionRefundsExpiredWalletOrder(t *testing.T) {
	t.Parallel()
	_, orders := measuredCommerce(t)
	wallet := func() string {
		return serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"}).Body.String()
	}
	if w := testCheckout(orders, checkoutBody); w.Code != http.StatusCreated {
		t.Fatalf("wallet checkout: %d %s", w.Code, w.Body)
	}
	if got := wallet(); !strings.Contains(got, `"balance_sen":4620`) {
		t.Fatalf("wallet checkout did not debit the account: %s", got)
	}
	almostRetained(t, orders)
	if w := testCheckout(orders, cashCheckout); w.Code != http.StatusCreated {
		t.Fatalf("checkout triggering retention: %d %s", w.Code, w.Body)
	}
	w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/detail/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusNotFound {
		t.Fatalf("expired order still in list: %d %s", w.Code, w.Body)
	}
	if got := wallet(); !strings.Contains(got, `"balance_sen":10000`) {
		t.Fatalf("retention erased an undelivered order without refunding its wallet payment: %s", got)
	}
}

func TestRetentionInvalidatesReportPageEpoch(t *testing.T) {
	t.Parallel()
	_, orders := measuredCommerce(t)
	type page struct {
		Next  string `json:"next"`
		Epoch *int   `json:"epoch"`
	}
	read := func(after string) page {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/internal/orders?limit=1&after="+after, nil)
		r.Header.Set("X-Service-Key", string(orders.callers["reports"]))
		w := httptest.NewRecorder()
		orders.ServeHTTP(w, r)
		var got page
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Epoch == nil || got.Next == "" {
			t.Fatalf("Orders page after %q: %d %s", after, w.Code, w.Body)
		}
		return got
	}
	almostRetained(t, orders)
	first := read("")
	if w := testCheckout(orders, cashCheckout); w.Code != http.StatusCreated {
		t.Fatalf("checkout triggering retention: %d %s", w.Code, w.Body)
	}
	second := read(first.Next)
	if *first.Epoch == *second.Epoch {
		t.Fatalf("retention left the Reports page epoch at %d while discarding orders from subsequent pages", *second.Epoch)
	}
}
