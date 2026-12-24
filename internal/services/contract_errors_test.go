// Contract error answers: the internal key checked before an untrusted body,
// Orders' errors and an Inventory outage, a full checkout key memory, and
// Accounts' signing reload.

package services

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestInternalKeyPrecedesUntrustedBody(t *testing.T) {
	s := newService(t, Config{Name: "inventory", Keys: testKeys("inventory")})
	request := httptest.NewRequest(http.MethodPost, "/internal/reservations", strings.NewReader(strings.Repeat("x", 5000)))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, request)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "service_key_required") {
		t.Fatalf("unauthenticated internal request: %d %s", w.Code, w.Body)
	}
}

func TestOrderContractErrorsAndInventoryOutage(t *testing.T) {
	stockService, orderService := newCommerce(t)
	probe := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "short"})
	var refusal apiError
	if probe.Code != http.StatusBadRequest || json.Unmarshal(probe.Body.Bytes(), &refusal) != nil || refusal.Error != "invalid_request" || refusal.Field != "Idempotency-Key" {
		t.Fatalf("short checkout key: %d %s", probe.Code, probe.Body)
	}
	for _, key := range []string{strings.Repeat("x", 15), strings.Repeat("x", 65), "this key has invalid spaces"} {
		w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: key})
		var problem apiError
		if w.Code != http.StatusBadRequest || json.Unmarshal(w.Body.Bytes(), &problem) != nil || problem.Error != "invalid_request" || problem.Field != "Idempotency-Key" {
			t.Errorf("invalid checkout identity: %d %s", w.Code, w.Body)
		}
	}
	// Keys at the wire contract's bounds place the order.
	cash := strings.Replace(checkoutBody, `"wallet"`, `"cash"`, 1)
	for _, key := range []string{strings.Repeat("x", 16), strings.Repeat("x", 64)} {
		w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: cash, subject: "cust-003", roles: "CUSTOMER", key: key})
		if w.Code != http.StatusCreated {
			t.Errorf("checkout key of %d characters: %d %s", len(key), w.Code, w.Body)
		}
	}
	for _, body := range []string{strings.Replace(checkoutBody, `"quantity":2`, `"quantity":0`, 1), strings.Replace(checkoutBody, `"payment":"wallet"`, `"payment":"other"`, 1), strings.Replace(checkoutBody, `"postcode":"59100"`, `"postcode":"1"`, 1)} {
		if w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: body, subject: "cust-003", roles: "CUSTOMER"}); w.Code != http.StatusBadRequest {
			t.Errorf("invalid checkout body: %d %s", w.Code, w.Body)
		}
	}
	stock := inventoryData(t, stockService)
	stockService.mu.Lock()
	merchant := slices.IndexFunc(stock.merchants, func(m Merchant) bool { return m.ID == "MER-005" })
	if merchant >= 0 {
		stock.merchants[merchant].Open = false
	}
	stockService.mu.Unlock()
	if merchant < 0 {
		t.Fatal("the seed has no merchant MER-005")
	}
	w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "merchant_closed") {
		t.Fatalf("closed merchant: %d %s", w.Code, w.Body)
	}
	secrets := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	var down atomic.Bool
	down.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		inventory.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	service := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
	w = serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "inventory-offline-key"})
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inventory_unavailable") {
		t.Fatalf("unavailable Inventory: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(service, fixture{method: "GET", path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"balance_sen":10000`) {
		t.Fatalf("an unavailable Inventory changed the wallet: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(service, fixture{method: "GET", path: "/orders/mine?limit=1", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"ORD-1004"`) {
		t.Fatalf("an unavailable Inventory changed the order list: %d %s", w.Code, w.Body)
	}
	// The outage is not kept as the key's answer: a retry tries again.
	down.Store(false)
	w = serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "inventory-offline-key"})
	if w.Code != http.StatusCreated {
		t.Fatalf("an Inventory outage was kept as the key's answer: %d %s", w.Code, w.Body)
	}
}

// A checkout memory full of keys younger than a day refuses a new keyed
// checkout rather than forget one a client may still retry.
func TestCheckoutRefusesWhenKeysFull(t *testing.T) {
	_, orderService := newCommerce(t)
	d, ok := orderService.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", orderService.data)
	}
	d.recent.limit = 1
	cash := strings.Replace(checkoutBody, `"wallet"`, `"cash"`, 1)
	var first, last string
	for i := 0; i < 8 && !d.recent.full(); i++ {
		w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: cash, subject: "cust-001", roles: "CUSTOMER", key: fmt.Sprintf("full-memory-key-%02d", i)})
		if w.Code != http.StatusCreated {
			t.Fatalf("checkout %d: %d %s", i, w.Code, w.Body)
		}
		var created struct {
			Order Order `json:"order"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = created.Order.ID
		}
		last = created.Order.ID
	}
	w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: cash, subject: "cust-001", roles: "CUSTOMER", key: "full-memory-key-next"})
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "checkout_busy") {
		t.Fatalf("checkout past a full memory: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: cash, subject: "cust-001", roles: "CUSTOMER", key: "full-memory-key-00"})
	var replayed struct {
		Order Order `json:"order"`
	}
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &replayed) != nil || replayed.Order.ID != first {
		t.Fatalf("the replay did not return the first order: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(orderService, fixture{method: "GET", path: "/orders/mine?limit=1", subject: "cust-001", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"`+last+`"`) {
		t.Fatalf("the replay changed the order list: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(orderService, fixture{method: "GET", path: "/orders/wallet", subject: "cust-001", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"balance_sen":10000`) {
		t.Fatalf("the replay changed the wallet: %d %s", w.Code, w.Body)
	}
}

func TestAccountsSigningReloadAndCredentialWork(t *testing.T) {
	s, _, file := accountService(t)
	d, ok := s.data.(*accounts)
	if !ok {
		t.Fatalf("accounts data is %T", s.data)
	}
	slots := d.hashing
	derived := make(chan struct{})
	d.hashing = derived
	login := func(body string) *httptest.ResponseRecorder {
		return serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: body})
	}
	for _, email := range []string{"customer1@fetch.test", "nobody@fetch.test"} {
		body, err := json.Marshal(map[string]string{"email": email, "password": "wrong-password"})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- login(string(body)) }()
		select {
		case <-derived:
			derived <- struct{}{}
		case w := <-done:
			t.Fatalf("%s answered %d without deriving a password key", email, w.Code)
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: sign-in never took a hashing slot", email)
		}
		select {
		case w := <-done:
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("%s: %d %s", email, w.Code, w.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: sign-in did not finish", email)
		}
	}
	d.hashing = slots
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("fetch-test-a"), []byte("fetch-test-b"))
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	w := serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: `{"email":"customer1@fetch.test","password":"FetchDemo2026!"}`})
	var response struct {
		Token string `json:"token"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &response) != nil {
		t.Fatal("signing reload login failed")
	}
	parts := strings.Split(response.Token, ".")
	if len(parts) != 3 {
		t.Fatal("invalid token shape")
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var selected struct {
		Kid string `json:"kid"`
	}
	if json.Unmarshal(header, &selected) != nil || selected.Kid != "fetch-test-b" {
		t.Fatal("Accounts did not use the updated signing settings")
	}
	if err = os.WriteFile(file, []byte(`{"kid":"bad"}`), 0600); err != nil {
		t.Fatal(err)
	}
	w = serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: `{"email":"customer1@fetch.test","password":"FetchDemo2026!"}`})
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), file) {
		t.Fatal("invalid signing settings did not fail safely")
	}
}
