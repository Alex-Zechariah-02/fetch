// Service boundaries: ambiguous JSON, request and key limits, control keys
// and a reset of every service back to its seed.

package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestServiceJSONBoundaries(t *testing.T) {
	s := newService(t, Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders})
	for _, body := range []string{`null`, `{"subject":"A valid title","message":"\ud800"}`, `{"subject":"A valid title","message":"\udc00"}`, "{\"subject\":\"A valid title\",\"message\":\"" + string([]byte{255}) + "\"}", `{"Subject":"A valid title","message":"text"}`, `{"subject":"A valid title","message":"text","message":"again"}`} {
		w := serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: body, subject: "cust-001", roles: "CUSTOMER"})
		if w.Code != http.StatusBadRequest {
			t.Errorf("ambiguous JSON accepted: %d %s", w.Code, w.Body)
		}
	}
	w := serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: `{"subject":"A valid title","message":"The literal \\ud800 is printed."}`, subject: "cust-001", roles: "CUSTOMER"})
	if w.Code != http.StatusCreated {
		t.Fatalf("literal escape refused: %d %s", w.Code, w.Body)
	}
}

func TestServiceRequestFieldsAreNotNullable(t *testing.T) {
	s := newService(t, Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders})
	for _, member := range []string{`"order":null`, `"request_ref":null`} {
		body := `{"subject":"Delivery question","message":"Please help",` + member + `}`
		w := serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: body, subject: "cust-001", roles: "CUSTOMER"})
		if w.Code != http.StatusBadRequest {
			t.Errorf("nullable request member accepted: %d", w.Code)
		}
	}
}

func TestServiceWriteQueryAndMediaBoundaries(t *testing.T) {
	s := newService(t, Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders})
	body := `{"subject":"Delivery question","message":"Where is my order?"}`
	if w := serviceRequest(s, fixture{method: "POST", path: "/support/tickets?unknown=x", body: body, subject: "cust-001", roles: "CUSTOMER"}); w.Code != http.StatusBadRequest {
		t.Errorf("write query accepted: %d", w.Code)
	}
	for _, types := range [][]string{{"application/json", "text/plain"}, {"application/json; charset=latin1"}, {"application/json; unknown=x"}} {
		r := httptest.NewRequest("POST", "/support/tickets", strings.NewReader(body))
		r.Header.Set("X-Gateway-Subject", "cust-001")
		r.Header.Set("X-Gateway-Roles", "CUSTOMER")
		for _, kind := range types {
			r.Header.Add("Content-Type", kind)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("media %v accepted: %d", types, w.Code)
		}
	}
}

func TestServiceBodyLimitsAndResetIsolation(t *testing.T) {
	inventory, orders := newCommerce(t)
	support := supportWith(t, orders)
	for _, tc := range []struct {
		s                    *Service
		path, subject, roles string
		limit                int
	}{
		{inventory, "/inventory/items/ITM-501", "merchant-005", "MERCHANT", 512},
		{inventory, "/inventory/stock/ITM-501", "merchant-005", "MERCHANT", 256},
		{orders, "/orders", "cust-001", "CUSTOMER", 4096},
		{support, "/support/tickets", "cust-001", "CUSTOMER", 16384},
		{support, "/support/reply/TKT-1001", "cust-002", "CUSTOMER", 16384},
	} {
		method := "POST"
		if strings.HasPrefix(tc.path, "/inventory/") {
			method = "PATCH"
		}
		w := serviceRequest(tc.s, fixture{method: method, path: tc.path, body: strings.Repeat(" ", tc.limit) + `{}`, subject: tc.subject, roles: tc.roles})
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s limit: %d %s", tc.path, w.Code, w.Body)
		}
	}
	// Every field at its declared maximum in four-byte characters fits.
	wide := func(n int) string { return strings.Repeat("\U0001F600", n) }
	ticket := `{"subject":"` + wide(120) + `","message":"` + wide(2000) + `","order":"ORD-1002","request_ref":"` + wide(64) + `"}`
	if w := serviceRequest(support, fixture{method: "POST", path: "/support/tickets", body: ticket, subject: "cust-002", roles: "CUSTOMER"}); w.Code != http.StatusCreated {
		t.Errorf("widest ticket: %d %s", w.Code, w.Body)
	}
	if w := serviceRequest(support, fixture{method: "POST", path: "/support/reply/TKT-1001", body: `{"message":"` + wide(2000) + `"}`, subject: "cust-002", roles: "CUSTOMER"}); w.Code != http.StatusOK {
		t.Errorf("widest reply: %d %s", w.Code, w.Body)
	}
	before := stateSum(t, orders)
	seed := stateSum(t, inventory)
	w := serviceRequest(inventory, fixture{method: "PATCH", path: "/inventory/stock/ITM-501", body: `{"delta":1}`, subject: "ops-01", roles: "OPERATIONS"})
	if w.Code != http.StatusOK || stateSum(t, inventory) == seed {
		t.Fatalf("stock change: %d %s", w.Code, w.Body)
	}
	reset := httptest.NewRequest("POST", "/reset", nil)
	reset.Header.Set("Authorization", "Bearer "+string(testSecret))
	response := httptest.NewRecorder()
	inventory.Control(testSecret).ServeHTTP(response, reset)
	if response.Code != http.StatusOK || stateSum(t, inventory) != seed {
		t.Fatalf("reset: %d %s", response.Code, response.Body)
	}
	if stateSum(t, orders) != before {
		t.Fatal("Inventory reset changed Orders")
	}
}

// An unconfirmed stock release does not undo or deny the cancel: the order
// is cancelled and refunded, the answer says so, and the compensation worker
// retries the release without any request arriving.
func TestCancellationReportsUnconfirmedStockRelease(t *testing.T) {
	inventory := newService(t, Config{Name: "inventory", Keys: testKeys("inventory")})
	released := make(chan struct{}, 1)
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() && r.Method == "DELETE" {
			w.WriteHeader(http.StatusServiceUnavailable)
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
	service := ordersService(t, server.URL)
	if w := serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "cancel-uncertain-key"}); w.Code != http.StatusCreated {
		t.Fatalf("checkout: %d %s", w.Code, w.Body)
	}
	fail.Store(true)
	w := serviceRequest(service, fixture{method: "POST", path: "/orders/cancel/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"cancelled"`) {
		t.Errorf("a completed cancel was answered %d %s", w.Code, w.Body)
	}
	w = serviceRequest(service, fixture{method: "GET", path: "/orders/detail/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("cancelled order: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(service, fixture{method: "GET", path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"balance_sen":10000`) {
		t.Fatalf("refunded wallet: %d %s", w.Code, w.Body)
	}
	fail.Store(false)
	body := awaitReleased(t, inventory, released)
	var stock struct {
		Reserved int `json:"reserved"`
	}
	if json.Unmarshal([]byte(body), &stock) != nil || stock.Reserved != 0 {
		t.Fatalf("pending release not settled: %s", body)
	}
}

func TestServiceControlKeyBound(t *testing.T) {
	s := newService(t, Config{Name: "inventory", Keys: testKeys("inventory")})
	bound, err := Bind(s, "127.0.0.1:0", "127.0.0.1:0", Ingress{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), s, bound, nil); err == nil || err.Error() != "control secret must contain 32 to 4096 bytes" {
		t.Fatalf("an empty control credential was answered %v", err)
	}
	if answers(bound.API()) || answers(bound.Control()) {
		t.Fatal("a refused Run left its listeners open")
	}
}

func TestEveryServiceResetReproducesSeed(t *testing.T) {
	stockService, orderService := newCommerce(t)
	orderServer := httptest.NewServer(orderService)
	t.Cleanup(orderServer.Close)
	reportService := newService(t, Config{Name: "reports", Keys: testKeys("reports"), OrdersURL: orderServer.URL})
	supportService := newService(t, Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders})
	accountsService, _, _ := accountService(t)
	services := []*Service{stockService, orderService, reportService, supportService, accountsService}
	before := make([]string, len(services))
	for i, service := range services {
		before[i] = stateSum(t, service)
	}
	if w := serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "reset-checkout-identity"}); w.Code != http.StatusCreated {
		t.Fatalf("checkout: %d %s", w.Code, w.Body)
	}
	if w := serviceRequest(supportService, fixture{method: "POST", path: "/support/tickets", body: `{"subject":"Delivery question","message":"Please help"}`, subject: "cust-001", roles: "CUSTOMER"}); w.Code != http.StatusCreated {
		t.Fatalf("ticket: %d %s", w.Code, w.Body)
	}
	if w := serviceRequest(reportService, fixture{method: "GET", path: "/reports/summary", subject: "ops-01", roles: "OPERATIONS"}); w.Code != http.StatusOK {
		t.Fatalf("summary: %d %s", w.Code, w.Body)
	}
	if w := serviceRequest(accountsService, fixture{method: "GET", path: "/accounts/me", subject: "cust-001", roles: "CUSTOMER"}); w.Code != http.StatusOK {
		t.Fatalf("account: %d %s", w.Code, w.Body)
	}
	if stateSum(t, stockService) == before[0] {
		t.Fatal("the checkout's reservation left Inventory at its seed")
	}
	if stateSum(t, orderService) == before[1] {
		t.Fatal("the checkout left Orders at its seed")
	}
	if stateSum(t, supportService) == before[3] {
		t.Fatal("the ticket left Support at its seed")
	}
	for i, service := range services {
		if len(service.recent.receipts)+len(service.calls.receipts) == 0 {
			t.Fatalf("%s arrival was not recorded", service.name)
		}
		request := httptest.NewRequest("POST", "/reset", nil)
		request.Header.Set("Authorization", "Bearer "+string(testSecret))
		response := httptest.NewRecorder()
		service.Control(testSecret).ServeHTTP(response, request)
		if response.Code != http.StatusOK || stateSum(t, service) != before[i] || len(service.recent.receipts)+len(service.calls.receipts) != 0 {
			t.Fatalf("%s did not reproduce its seed and clear receipts", service.name)
		}
	}
}

// ordersService is an Orders service at url, closed when the test ends.
func ordersService(t *testing.T, url string) *Service {
	t.Helper()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: url})
	return s
}
