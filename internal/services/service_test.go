// Inventory: the public contract, state reset and limits, reservation
// transactions, refusals and ownership, the gateway's stock permission, and a
// run that stops the listeners it owns.

package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// freeAddress is a loopback address with a port nothing listens on now.
func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

// answers reports whether address accepts a connection within wait,
// trying once when wait is zero.
func answers(address string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		if conn, err := net.DialTimeout("tcp", address, time.Second); err == nil {
			conn.Close()
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestInventoryPublicContract(t *testing.T) {
	s, err := New(Config{Name: "inventory", Keys: testKeys("inventory")})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/inventory/categories", "/inventory/merchants", "/inventory/merchants/MER-001", "/inventory/search?q=nasi", "/inventory/items/ITM-001"} {
		response := httptest.NewRecorder()
		s.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		if response.Code != http.StatusOK || response.Header().Get("X-Service") != "inventory" {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body)
		}
		var body map[string]json.RawMessage
		if json.Unmarshal(response.Body.Bytes(), &body) != nil {
			t.Fatalf("invalid JSON: %s", response.Body)
		}
	}
}

func TestInventoryStateResetAndLimits(t *testing.T) {
	s := newService(t, Config{Name: "inventory", Keys: testKeys("inventory")})
	before := stateSum(t, s)
	call := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Gateway-Subject", "merchant-005")
		r.Header.Set("X-Gateway-Roles", "MERCHANT")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	if w := call("PATCH", "/inventory/stock/ITM-501", `{"delta":5}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"stock":45`) {
		t.Fatalf("adjust: %d %s", w.Code, w.Body)
	}
	if w := call("PATCH", "/inventory/items/ITM-501", `{"price_sen":3000,"available":false}`); w.Code != http.StatusOK {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	if stateSum(t, s) == before {
		t.Fatal("mutations did not change state")
	}
	for _, tc := range []struct {
		path, body, code string
		status           int
	}{
		{"/inventory/items/ITM-501", `{"Price_sen":100}`, "invalid_request", http.StatusBadRequest},
		{"/inventory/stock/ITM-501", `{"Delta":1}`, "invalid_request", http.StatusBadRequest},
		{"/inventory/items/ITM-501", `{"available":null}`, "invalid_request", http.StatusBadRequest},
		{"/inventory/items/ITM-501", strings.Repeat(" ", 512) + `{}`, "payload_too_large", http.StatusRequestEntityTooLarge},
		{"/inventory/stock/ITM-501", strings.Repeat(" ", 256) + `{}`, "payload_too_large", http.StatusRequestEntityTooLarge},
	} {
		w := call("PATCH", tc.path, tc.body)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), `"error":"`+tc.code+`"`) {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body)
		}
	}
	if w := call("GET", "/inventory/items/ITM-501", `{}`); w.Code != http.StatusBadRequest {
		t.Errorf("GET body: %d", w.Code)
	}
	call(strings.Repeat("X", 33), "/inventory/items/ITM-501", "")
	got := s.recent.receipts[len(s.recent.receipts)-1].Method
	if got != strings.Repeat("X", 32) {
		t.Fatalf("receipt method %q", got)
	}
	control := s.Control(testSecret)
	r := httptest.NewRequest("POST", "/reset", nil)
	r.Header.Set("Authorization", "Bearer "+string(testSecret))
	w := httptest.NewRecorder()
	control.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("X-Service") != "inventory" || stateSum(t, s) != before || len(s.recent.receipts) != 0 {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	for _, item := range s.data.(*inventory).items {
		view := publicItem(item)
		if view.Description == "" {
			t.Errorf("missing description for %s", view.ID)
		}
		data, _ := json.Marshal(view)
		if bytes.Contains(data, []byte(`"stock":`)) || bytes.Contains(data, []byte(`"reserved":`)) {
			t.Fatalf("public stock leak: %s", data)
		}
	}
}

func TestInventoryReservationTransactions(t *testing.T) {
	secret := testKeyset["orders"]
	s := newService(t, Config{Name: "inventory", Keys: testKeys("inventory")})
	call := func(method, path, body, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Service-Key", string(secret))
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":2}]}`
	w := call("POST", "/internal/reservations", body, "reservation-first-01")
	if w.Code != http.StatusOK {
		t.Fatalf("reserve: %d %s", w.Code, w.Body)
	}
	first := w.Body.String()
	if w = call("POST", "/internal/reservations", body, "reservation-first-01"); w.Code != http.StatusOK || w.Body.String() != first {
		t.Fatalf("duplicate reservation: %d %s", w.Code, w.Body)
	}
	if s.data.(*inventory).item("ITM-501").Reserved != 2 {
		t.Fatal("duplicate reservation applied twice")
	}
	if w = call("POST", "/internal/reservations", strings.ReplaceAll(body, `"quantity":2`, `"quantity":3`), "reservation-first-01"); w.Code != http.StatusConflict {
		t.Fatalf("conflict: %d %s", w.Code, w.Body)
	}
	if w = call("POST", "/internal/reservations", `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1},{"item":"ITM-503","quantity":1}]}`, "reservation-out-of-stock"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"field":"items[1].item"`) {
		t.Fatalf("out of stock: %d %s", w.Code, w.Body)
	}
	if s.data.(*inventory).item("ITM-501").Reserved != 2 {
		t.Fatal("failed multi-item reservation half-applied")
	}
	for range 2 {
		if w = call("DELETE", "/internal/reservations/reservation-first-01", "", "reservation-first-01"); w.Code != http.StatusOK {
			t.Fatalf("release: %d %s", w.Code, w.Body)
		}
	}
	if s.data.(*inventory).item("ITM-501").Reserved != 0 {
		t.Fatal("release did not restore stock")
	}
}

func TestServiceRunStopsOwnedListeners(t *testing.T) {
	// Real listener lifecycle, with addresses allocated independently of the
	// frontend's fixed ports.
	s := newService(t, Config{Name: "inventory", Keys: testKeys("inventory")})
	listen, control := freeAddress(t), freeAddress(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, s, listen, control, testSecret, Ingress{}) }()
	for _, address := range []string{listen, control} {
		if !answers(address, 5*time.Second) {
			cancel()
			t.Fatalf("%s never listened: %v", address, <-done)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{listen, control} {
		if answers(address, 0) {
			t.Errorf("%s still listens after Run returned", address)
		}
	}
	// On 127.0.0.1 the services call each other in plain HTTP at the API's
	// port, so TLS there is refused before anything listens; another
	// loopback address passes this check (and stops at the missing files).
	tls := Ingress{Certificate: "cert.pem", Key: "key.pem", ClientCA: "ca.pem"}
	const refused = "another address than 127.0.0.1"
	if err := Run(ctx, s, "127.0.0.1:0", "127.0.0.1:0", testSecret, tls); err == nil || !strings.Contains(err.Error(), refused) {
		t.Fatalf("TLS on 127.0.0.1: %v", err)
	}
	if err := Run(ctx, s, "127.0.0.3:0", "127.0.0.1:0", testSecret, tls); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("TLS on 127.0.0.3: %v", err)
	}
	// Every interface, and a network address this machine could bind, are
	// refused without TLS.
	network := networkAddress(t)
	for _, tc := range []struct{ listen, want string }{
		{"0.0.0.0:0", `"0.0.0.0:0": an API listens on one interface's literal IP address and a port`},
		{network, network + " is not a loopback address: set -tls-cert, -tls-key and -client-ca so only the gateway can connect"},
	} {
		if err := Run(ctx, s, tc.listen, "127.0.0.1:0", testSecret, Ingress{}); err == nil || err.Error() != tc.want {
			t.Fatalf("service listener %s: %v", tc.listen, err)
		}
	}
}

// networkAddress is a non-loopback IPv4 address of this machine with port 0.
func networkAddress(t *testing.T) string {
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		network, ok := address.(*net.IPNet)
		if !ok {
			continue
		}
		if ip, valid := netip.AddrFromSlice(network.IP); valid && ip.Unmap().Is4() && ip.IsGlobalUnicast() {
			return netip.AddrPortFrom(ip.Unmap(), 0).String()
		}
	}
	t.Skip("this machine has no non-loopback IPv4 address")
	return ""
}

func TestInventoryRefusalsAndOwnership(t *testing.T) {
	s, err := New(Config{Name: "inventory", Keys: testKeys("inventory")})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path, body, subject, roles, code string
		status                                   int
	}{
		{"GET", "/inventory/search?q=x", "", "", "", "invalid_query", http.StatusBadRequest},
		{"GET", "/inventory/search?q=nasi&section=other", "", "", "", "invalid_query", http.StatusBadRequest},
		{"GET", "/inventory/merchants?limit=0", "", "", "", "invalid_query", http.StatusBadRequest},
		{"GET", "/inventory/merchants?unknown=x", "", "", "", "invalid_query", http.StatusBadRequest},
		{"GET", "/inventory/items/ITM-999", "", "", "", "not_found", http.StatusNotFound},
		{"PATCH", "/inventory/items/ITM-501", `{"price_sen":500}`, "merchant-001", "MERCHANT", "not_found", http.StatusNotFound},
		{"PATCH", "/inventory/items/ITM-501", `{}`, "merchant-005", "MERCHANT", "invalid_change", http.StatusUnprocessableEntity},
		{"PATCH", "/inventory/items/ITM-501", `{"price_sen":49}`, "merchant-005", "MERCHANT", "invalid_change", http.StatusUnprocessableEntity},
		{"PATCH", "/inventory/stock/ITM-501", `{"delta":0}`, "merchant-005", "MERCHANT", "invalid_change", http.StatusUnprocessableEntity},
		{"PATCH", "/inventory/stock/ITM-501", `{"delta":-41}`, "merchant-005", "MERCHANT", "insufficient_stock", http.StatusConflict},
		{"PATCH", "/inventory/stock/ITM-501", `{"delta":1,"delta":2}`, "merchant-005", "MERCHANT", "invalid_request", http.StatusBadRequest},
		{"GET", "/inventory/stock/ITM-501", "", "merchant-001", "MERCHANT", "not_found", http.StatusNotFound},
		{"POST", "/internal/reservations", `{}`, "", "", "service_key_required", http.StatusUnauthorized},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Gateway-Subject", tc.subject)
		r.Header.Set("X-Gateway-Roles", tc.roles)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var body struct{ Error, Message string }
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || w.Code != tc.status || body.Error != tc.code || body.Message == "" || w.Header().Get("X-Service") != "inventory" {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
}

func TestInventoryStockHonorsGatewayPermissionAndMerchantOwnership(t *testing.T) {
	s, err := New(Config{Name: "inventory", Keys: testKeys("inventory")})
	if err != nil {
		t.Fatal(err)
	}
	// The service receives an already permitted request from the gateway.
	// Stock ownership is restricted for merchants, not a second role policy.
	for _, tc := range []struct {
		method, body, subject, roles string
		status                       int
	}{
		{"GET", "", "cust-001", "CUSTOMER", http.StatusOK},
		{"PATCH", `{"delta":1}`, "cust-001", "CUSTOMER", http.StatusOK},
		{"GET", "", "merchant-001", "MERCHANT", http.StatusNotFound},
		{"PATCH", `{"delta":1}`, "merchant-001", "MERCHANT", http.StatusNotFound},
		{"GET", "", "merchant-005", "MERCHANT", http.StatusOK},
		{"GET", "", "ops-01", "OPERATIONS", http.StatusOK},
		{"GET", "", "", "", http.StatusNotFound},
	} {
		response := serviceRequest(s, tc.method, "/inventory/stock/ITM-501", tc.body, tc.subject, tc.roles, "")
		if response.Code != tc.status {
			t.Errorf("%s role=%s stock: %d want %d", tc.method, tc.roles, response.Code, tc.status)
		}
	}
}
