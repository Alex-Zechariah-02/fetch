// Orders: checkout and cancellation, route and error answers, and the order
// status graph.

package services

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// testKeys are the internal call keys service name holds in a test.
func testKeys(name string) map[string][]byte {
	return newSecrets().keys(name)
}

type secretSet struct {
	control []byte
	callers map[string][]byte
}

func newSecrets() secretSet {
	return secretSet{
		control: []byte(randomID() + randomID()),
		callers: map[string][]byte{
			"orders":  []byte(randomID() + randomID()),
			"reports": []byte(randomID() + randomID()),
			"support": []byte(randomID() + randomID()),
		},
	}
}

func (s secretSet) keys(name string) map[string][]byte {
	keys := map[string][]byte{}
	for _, key := range needs(name) {
		keys[key] = s.caller(key)
	}
	return keys
}

func (s secretSet) caller(name string) []byte {
	return slices.Clone(s.callers[name])
}

func reportsKeys(orders *Service) map[string][]byte {
	return map[string][]byte{"reports": slices.Clone(orders.callers["reports"])}
}

// newService is New for a test: a failure stops the test, and the
// service's log is discarded unless cfg names one.
// unusedOrders is an Orders origin for a Support API that a test never
// has check an order reference.
const unusedOrders = "http://127.0.0.1:9"

// awaitReleased waits up to ten seconds for the compensation worker to
// release ITM-501's reservations at inventory and returns its stock answer.
func awaitReleased(t *testing.T, inventory *Service, released <-chan struct{}) string {
	t.Helper()
	select {
	case <-released:
	case <-time.After(10 * time.Second):
	}
	w := serviceRequest(inventory, fixture{method: "GET", path: "/inventory/stock/ITM-501", subject: "ops-01", roles: "OPERATIONS"})
	return w.Body.String()
}

// supportWith is a Support API that checks order references with orders.
func supportWith(t *testing.T, orders *Service) *Service {
	t.Helper()
	server := httptest.NewServer(orders)
	t.Cleanup(server.Close)
	return newService(t, Config{Name: "support", Keys: map[string][]byte{"support": slices.Clone(orders.callers["support"])}, OrdersURL: server.URL})
}

// mustState is the service's state, failing the test when it cannot be encoded.
func mustState(t *testing.T, s *Service) State {
	t.Helper()
	state, err := s.state()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// stateSum is the digest of the service's state.
func stateSum(t *testing.T, s *Service) string { return mustState(t, s).SHA256 }

func newService(t *testing.T, cfg Config) *Service {
	t.Helper()
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	s, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s
}

const checkoutBody = `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":2}],"address":{"line1":"12 Jalan Telawi 3","line2":"","postcode":"59100","city":"Kuala Lumpur","state":"Wilayah Persekutuan Kuala Lumpur"},"payment":"wallet","note":"Please ring the bell"}`

func newCommerce(t *testing.T) (*Service, *Service) {
	t.Helper()
	s := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: s.keys("inventory")})
	server := httptest.NewServer(inventory)
	t.Cleanup(server.Close)
	orders := newService(t, Config{Name: "orders", Keys: s.keys("orders"), InventoryURL: server.URL})
	return inventory, orders
}

// fixture is one request a test sends: its method, path and JSON body, the
// caller's identity headers, and its Idempotency-Key when key is set.
type fixture struct {
	method, path, body string
	subject, roles     string
	key                string
}

func serviceRequest(s *Service, f fixture) *httptest.ResponseRecorder {
	r := httptest.NewRequest(f.method, f.path, strings.NewReader(f.body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Gateway-Subject", f.subject)
	r.Header.Set("X-Gateway-Roles", f.roles)
	if f.key != "" {
		r.Header.Set("Idempotency-Key", f.key)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestOrderCheckoutAndCancellation(t *testing.T) {
	inventory, orders := newCommerce(t)
	w := serviceRequest(orders, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "checkout-idempotent-01"})
	if w.Code != http.StatusCreated || w.Header().Get("X-Service") != "orders" {
		t.Fatalf("checkout: %d %s", w.Code, w.Body)
	}
	var created struct {
		Order Order `json:"order"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Order.ID != "ORD-1005" || created.Order.Total != 5380 || created.Order.DeliveryFee != 0 || created.Order.Customer != "cust-003" {
		t.Fatalf("order: %s", w.Body)
	}
	first := w.Body.String()
	w = serviceRequest(orders, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "checkout-idempotent-01"})
	if w.Code != http.StatusCreated || w.Body.String() != first {
		t.Fatalf("replay: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(orders, fixture{method: "POST", path: "/orders", body: strings.Replace(checkoutBody, `"quantity":2`, `"quantity":1`, 1), subject: "cust-003", roles: "CUSTOMER", key: "checkout-idempotent-01"})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "idempotency_conflict") {
		t.Fatalf("conflict: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(orders, fixture{method: "GET", path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"balance_sen":4620`) {
		t.Fatalf("wallet: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(inventory, fixture{method: "GET", path: "/inventory/stock/ITM-501", subject: "ops-01", roles: "OPERATIONS"})
	if !strings.Contains(w.Body.String(), `"reserved":2`) {
		t.Fatalf("reservation: %s", w.Body)
	}
	w = serviceRequest(orders, fixture{method: "POST", path: "/orders/cancel/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"cancelled"`) {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(orders, fixture{method: "GET", path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
	if !strings.Contains(w.Body.String(), `"balance_sen":10000`) {
		t.Fatalf("refund: %s", w.Body)
	}
	w = serviceRequest(inventory, fixture{method: "GET", path: "/inventory/stock/ITM-501", subject: "ops-01", roles: "OPERATIONS"})
	if !strings.Contains(w.Body.String(), `"reserved":0`) {
		t.Fatalf("release: %s", w.Body)
	}
	w = serviceRequest(orders, fixture{method: "POST", path: "/orders/cancel/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusConflict {
		t.Fatalf("second refund: %d %s", w.Code, w.Body)
	}
}

func TestOrderRoutesAndErrors(t *testing.T) {
	_, service := newCommerce(t)
	for _, tc := range []struct {
		method, path, body, subject, roles, code string
		status                                   int
	}{
		{"GET", "/orders/quote?merchant=MER-005", "", "cust-001", "CUSTOMER", "", http.StatusOK},
		{"GET", "/orders/mine?limit=1", "", "cust-001", "CUSTOMER", "", http.StatusOK},
		{"GET", "/orders/wallet", "", "cust-001", "CUSTOMER", "", http.StatusOK},
		{"GET", "/orders/detail/ORD-1002", "", "cust-002", "CUSTOMER", "", http.StatusOK},
		{"GET", "/orders/detail/ORD-1002", "", "cust-001", "CUSTOMER", "not_found", http.StatusNotFound},
		{"GET", "/orders/merchant?status=placed", "", "merchant-001", "MERCHANT", "", http.StatusOK},
		{"GET", "/orders/jobs", "", "rider-01", "RIDER", "", http.StatusOK},
		{"GET", "/orders?status=placed&limit=5", "", "support-01", "SUPPORT", "", http.StatusOK},
		{"GET", "/orders?status=unknown", "", "support-01", "SUPPORT", "invalid_query", http.StatusBadRequest},
		{"POST", "/orders", strings.Replace(checkoutBody, "ITM-501", "ITM-503", 1), "cust-003", "CUSTOMER", "out_of_stock", http.StatusConflict},
		{"POST", "/orders", strings.ReplaceAll(strings.ReplaceAll(checkoutBody, "MER-005", "MER-004"), "ITM-501", "ITM-033"), "cust-003", "CUSTOMER", "item_unavailable", http.StatusUnprocessableEntity},
		{"POST", "/orders", strings.Replace(checkoutBody, "ITM-501", "ITM-001", 1), "cust-003", "CUSTOMER", "mixed_merchants", http.StatusUnprocessableEntity},
		{"POST", "/orders", strings.Replace(checkoutBody, `"quantity":2`, `"quantity":4`, 1), "cust-003", "CUSTOMER", "insufficient_wallet", http.StatusConflict},
		{"POST", "/orders/ready/ORD-1001", "", "merchant-001", "MERCHANT", "invalid_transition", http.StatusConflict},
	} {
		w := serviceRequest(service, fixture{method: tc.method, path: tc.path, body: tc.body, subject: tc.subject, roles: tc.roles})
		if w.Code != tc.status || tc.code != "" && !strings.Contains(w.Body.String(), `"error":"`+tc.code+`"`) {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}

	// A customer's page equals the one cut from the whole list sorted newest
	// first, for every cursor, also another customer's order as the cursor.
	data, ok := service.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", service.data)
	}
	all := slices.Clone(data.list)
	slices.SortFunc(all, func(a, b Order) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	for _, customer := range []string{"cust-001", "cust-002", "cust-003"} {
		for i := -1; i < len(all); i += 7 {
			after, want := "", []string{}
			for _, order := range all[i+1:] {
				if order.Customer == customer && len(want) < 4 {
					want = append(want, order.ID)
				}
			}
			if i >= 0 {
				after = "&after=" + all[i].ID
			}
			w := serviceRequest(service, fixture{method: "GET", path: "/orders/mine?limit=3" + after, subject: customer, roles: "CUSTOMER"})
			var page struct {
				Items []Order `json:"items"`
				Next  string  `json:"next"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", customer, after, w.Code, w.Body)
			}
			got := []string{}
			for _, order := range page.Items {
				got = append(got, order.ID)
			}
			wantNext := ""
			if len(want) > 3 {
				wantNext, want = want[2], want[:3]
			}
			if !slices.Equal(got, want) || page.Next != wantNext {
				t.Fatalf("%s%s: got %v next %q, want %v next %q", customer, after, got, page.Next, want, wantNext)
			}
		}
	}
}

func TestOrderStatusGraph(t *testing.T) {
	_, orders := newCommerce(t)
	for _, tc := range []struct {
		path, subject, roles, status string
		code                         int
	}{
		{"accept", "merchant-001", "MERCHANT", "accepted", http.StatusOK},
		{"ready", "merchant-001", "MERCHANT", "ready", http.StatusOK},
		{"pickup", "rider-01", "RIDER", "picked_up", http.StatusOK},
		{"pickup", "rider-02", "RIDER", "already_assigned", http.StatusConflict},
		{"deliver", "rider-02", "RIDER", "not_found", http.StatusNotFound},
		{"deliver", "rider-01", "RIDER", "delivered", http.StatusOK},
		{"cancel", "cust-001", "CUSTOMER", "invalid_transition", http.StatusConflict},
	} {
		w := serviceRequest(orders, fixture{method: "POST", path: "/orders/" + tc.path + "/ORD-1001", subject: tc.subject, roles: tc.roles})
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.status) {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body)
		}
	}
}
