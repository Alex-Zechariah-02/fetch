// The service lock is not held while another service is called: one test
// keeps Inventory waiting and checks what Orders still does meanwhile, and one
// checks that the work outside the lock obeys the context it is given.

package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A call to another service does not hold the service lock: while Inventory
// keeps a checkout and a quote waiting, Orders answers a read. A second
// request with the waiting checkout's key makes no second reservation; it
// waits and replays the first answer, and one order is placed.
func TestServiceCallsReleaseLock(t *testing.T) {
	secrets := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	held := make(chan struct{})
	var heldOnce sync.Once
	release := func() { heldOnce.Do(func() { close(held) }) }
	arrived := make(chan struct{}, 8)
	var reservations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/internal/reservations" {
			reservations.Add(1)
		}
		arrived <- struct{}{}
		<-held
		inventory.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(release)
	orderService := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
	reached := func(what string) {
		t.Helper()
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s never reached Inventory", what)
		}
	}
	const key = "lock-released-checkout"
	checkout := func() *httptest.ResponseRecorder {
		return serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: key})
	}

	var first, quote, second *httptest.ResponseRecorder
	var wg sync.WaitGroup
	wg.Go(func() { first = checkout() })
	reached("the checkout")
	wg.Go(func() {
		quote = serviceRequest(orderService, fixture{method: "GET", path: "/orders/quote?merchant=MER-001", subject: "cust-003", roles: "CUSTOMER"})
	})
	reached("the quote")
	wg.Go(func() { second = checkout() })

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serviceRequest(orderService, fixture{method: "GET", path: "/orders/wallet", subject: "cust-003", roles: "CUSTOMER"})
	}()
	select {
	case w := <-answered:
		if w.Code != http.StatusOK {
			t.Fatalf("wallet while Inventory waits: %d %s", w.Code, w.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Orders answered nothing while a call to Inventory waited")
	}

	release()
	wg.Wait()
	if first.Code != http.StatusCreated || quote.Code != http.StatusOK {
		t.Fatalf("after Inventory answered: checkout %d %s, quote %d %s", first.Code, first.Body, quote.Code, quote.Body)
	}
	if second.Code != http.StatusCreated || second.Body.String() != first.Body.String() {
		t.Fatalf("the same key while the first waited: %d %s", second.Code, second.Body)
	}
	if n := reservations.Load(); n != 1 {
		t.Fatalf("%d reservations for one checkout key", n)
	}
	seeded := 0
	for _, order := range seedOrders() {
		if order.Customer == "cust-003" {
			seeded++
		}
	}
	count := 0
	after := ""
	for {
		w := serviceRequest(orderService, fixture{method: "GET", path: "/orders/mine?limit=100" + after, subject: "cust-003", roles: "CUSTOMER"})
		var page struct {
			Items []Order `json:"items"`
			Next  string  `json:"next"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("orders/mine: %d %s", w.Code, w.Body)
		}
		count += len(page.Items)
		if page.Next == "" {
			break
		}
		after = "&after=" + page.Next
	}
	if count != seeded+1 {
		t.Fatalf("%d orders of cust-003, want one more than the seed", count)
	}
}

// The work that a service does outside its lock runs under the context that
// outside hands over: when that one has ended, the request is refused and no
// other service is called.
func TestOutsideContextReachesTheCall(t *testing.T) {
	t.Parallel()
	ended := func(outside func(context.Context, func(context.Context))) func(context.Context, func(context.Context)) {
		return func(ctx context.Context, call func(context.Context)) {
			done, cancel := context.WithCancel(ctx)
			cancel()
			outside(done, call)
		}
	}
	for _, c := range []struct {
		name    string
		request fixture
		status  int
	}{
		{"orders", fixture{method: "GET", path: "/orders/quote?merchant=MER-001", subject: "cust-003", roles: "CUSTOMER"}, http.StatusServiceUnavailable},
		{"support", fixture{method: "POST", path: "/support/tickets", body: `{"subject":"Delivery question","message":"Where is it?","order":"ORD-1001"}`, subject: "cust-001", roles: "CUSTOMER"}, http.StatusServiceUnavailable},
		{"reports", fixture{method: "GET", path: "/reports/summary", subject: "admin-01", roles: "OPERATIONS"}, http.StatusServiceUnavailable},
		{"accounts", fixture{method: "POST", path: "/accounts/login", body: `{"email":"customer1@fetch.test","password":"FetchDemo2026!"}`}, 499},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
			t.Cleanup(server.Close)
			cfg := Config{Name: c.name, Keys: testKeys(c.name)}
			switch callee, _ := Callee(c.name); callee {
			case "inventory":
				cfg.InventoryURL = server.URL
			case "orders":
				cfg.OrdersURL = server.URL
			}
			var s *Service
			if c.name == "accounts" {
				s, _, _ = accountService(t)
			} else {
				s = newService(t, cfg)
			}
			switch d := s.data.(type) {
			case *orders:
				d.outside = ended(d.outside)
			case *support:
				d.outside = ended(d.outside)
			case *reports:
				d.outside = ended(d.outside)
			case *accounts:
				d.outside = ended(d.outside)
			default:
				t.Fatalf("%s data is %T", c.name, s.data)
			}
			if w := serviceRequest(s, c.request); w.Code != c.status || calls.Load() != 0 {
				t.Fatalf("%d %s after %d calls, want %d and no call", w.Code, w.Body, calls.Load(), c.status)
			}
		})
	}
}
