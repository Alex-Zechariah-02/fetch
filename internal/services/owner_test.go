// Orders names its process to Inventory: one owner on every internal call,
// and reconciliation at start until Inventory accepts it.

package services

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func ownerHex(value string) bool {
	if len(value) != 32 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func TestOrdersSendsOwnerOnInventoryCalls(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	type call struct {
		method string
		path   string
		owner  string
	}
	seen := make(chan call, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observed := call{method: r.Method, path: r.URL.Path, owner: r.Header.Get("X-Reservation-Owner")}
		select {
		case seen <- observed:
		default:
		}
		if r.Method == http.MethodPost && r.URL.Path == "/internal/reservations/reconcile" {
			w.WriteHeader(http.StatusOK)
			return
		}
		inventory.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	service := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
	service.start()
	w := serviceRequest(service, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "owner-checkout-0001"})
	if w.Code != http.StatusCreated {
		t.Fatalf("checkout: %d %s", w.Code, w.Body)
	}
	w = serviceRequest(service, fixture{method: "POST", path: "/orders/cancel/ORD-1005", subject: "cust-003", roles: "CUSTOMER"})
	if w.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	calls := []call{}
	timeout := time.After(10 * time.Second)
	for len(calls) < 3 {
		select {
		case got := <-seen:
			calls = append(calls, got)
		case <-timeout:
			t.Fatalf("Inventory calls: got %d, want 3", len(calls))
		}
	}
	reservations := 0
	owner := ""
	for _, got := range calls {
		if !ownerHex(got.owner) {
			t.Fatalf("X-Reservation-Owner %q", got.owner)
		}
		if owner == "" {
			owner = got.owner
		} else if got.owner != owner {
			t.Fatalf("owners %q and %q differ", owner, got.owner)
		}
		if got.method == http.MethodPost && got.path == "/internal/reservations" {
			reservations++
		}
	}
	if owner != service.instance {
		t.Fatalf("owner %q is not the service instance %q", owner, service.instance)
	}
	if reservations != 1 {
		t.Fatalf("reservation calls: got %d, want 1", reservations)
	}
}

func TestOrdersReconcilesInventoryAtStart(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	type call struct {
		method string
		path   string
		body   string
		key    string
	}
	seen := make(chan call, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reconcile body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		observed := call{method: r.Method, path: r.URL.Path, body: string(data), key: r.Header.Get("Idempotency-Key")}
		select {
		case seen <- observed:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	service := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
	service.start()
	var got call
	select {
	case got = <-seen:
	case <-time.After(10 * time.Second):
		t.Fatal("Inventory was never asked to reconcile")
	}
	if got.method != http.MethodPost || got.path != "/internal/reservations/reconcile" {
		t.Fatalf("reconcile request: %s %s", got.method, got.path)
	}
	if got.key != "" {
		t.Fatalf("reconcile Idempotency-Key %q", got.key)
	}
	var body struct {
		Owner string `json:"owner"`
	}
	if err := json.Unmarshal([]byte(got.body), &body); err != nil {
		t.Fatalf("reconcile body %q: %v", got.body, err)
	}
	if body.Owner != service.instance || !ownerHex(body.Owner) {
		t.Fatalf("reconcile owner %q, service instance %q", body.Owner, service.instance)
	}
}

func TestOrdersReconcileRetriesUntilOK(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		service := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
		d, ok := service.data.(*orders)
		if !ok {
			t.Fatalf("orders data is %T", service.data)
		}
		d.inventory.http.Transport = atOnce(func(r *http.Request) (*http.Response, error) {
			status := http.StatusNotFound
			if r.Method == http.MethodPost && r.URL.Path == reconcilePath {
				if calls.Add(1) < 3 {
					status = http.StatusServiceUnavailable
				} else {
					status = http.StatusOK
				}
			}
			return &http.Response{
				StatusCode: status,
				Header:     http.Header{},
				Request:    r,
				Body:       io.NopCloser(strings.NewReader("{}")),
			}, nil
		})
		service.start()
		synctest.Sleep(10 * maxReleaseDelay)
		if got := calls.Load(); got != 3 {
			t.Fatalf("reconcile calls: got %d, want 3", got)
		}
	})
}

func TestOrdersCloseStopsReconciliation(t *testing.T) {
	t.Parallel()
	called := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/internal/reservations/reconcile" {
			select {
			case called <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	service, err := New(t.Context(), Config{Name: "orders", Keys: newSecrets().keys("orders"), InventoryURL: server.URL, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	service.start()
	select {
	case <-called:
	case <-time.After(10 * time.Second):
		service.close()
		t.Fatal("reconciliation never reached Inventory")
	}
	done := make(chan time.Duration, 1)
	go func() {
		started := time.Now()
		service.close()
		done <- time.Since(started)
	}()
	select {
	case elapsed := <-done:
		if elapsed > 2*time.Second {
			t.Fatalf("close took %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close did not return within 2 s")
	}
}

func TestOwnerFormat(t *testing.T) {
	t.Parallel()
	if !validOwner(randomID()) {
		t.Fatal("randomID does not make a valid owner")
	}
	if validOwner(strings.Repeat("a", 33)) {
		t.Fatal("a longer owner is valid")
	}
	if validOwner(strings.Repeat("A", 32)) {
		t.Fatal("an owner in capitals is valid")
	}
}
