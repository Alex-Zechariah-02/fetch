// A receipt of an internal call names the request that caused the call.

package services

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestInternalReceiptNamesTheCausingRequest(t *testing.T) {
	t.Parallel()
	inventory, service := newCommerce(t)
	d, ok := service.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", service.data)
	}
	r := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(checkoutBody))
	for name, value := range map[string]string{"Content-Type": "application/json", "X-Gateway-Subject": "cust-003", "X-Gateway-Roles": "CUSTOMER", "X-Request-Id": "checkout-1"} {
		r.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	service.ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("checkout: %d %s", w.Code, w.Body)
	}
	// Work that no request caused.
	d.locked(func() { d.drop(t.Context(), strings.Repeat("a", 64), time.Now().Add(cleanupTimeout)) })
	// A caller without a service's key.
	r = httptest.NewRequest(http.MethodPost, reservationsPath, nil)
	r.Header.Set("X-Request-Id", "forged")
	w = httptest.NewRecorder()
	inventory.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a call without a service key: %d %s", w.Code, w.Body)
	}

	receipts, _ := controlReceipts(t, inventory)
	want := []string{"checkout-1", "", ""}
	if len(receipts) != len(want) {
		t.Fatalf("Inventory holds %d receipts, want %d: %+v", len(receipts), len(want), receipts)
	}
	for i, receipt := range receipts {
		if receipt.RequestID != want[i] {
			t.Errorf("receipt %d (%s %s) names request %q, want %q", i, receipt.Method, receipt.Target, receipt.RequestID, want[i])
		}
	}
}
