// A request whose call outside the lock overlapped a reset is refused, and
// the data the reset seeded is unchanged.

package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// A quote or a checkout whose Inventory call overlapped a reset is refused
// and writes nothing into the reset data.
func TestOrdersResetDuringOutsideCall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		call func(*Service) *httptest.ResponseRecorder
	}{
		{"quote", func(service *Service) *httptest.ResponseRecorder {
			return serviceRequest(service, fixture{method: http.MethodGet, path: "/orders/quote?merchant=MER-005", subject: "cust-003", roles: "CUSTOMER"})
		}},
		{"checkout", func(service *Service) *httptest.ResponseRecorder {
			return testCheckout(service, checkoutBody)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, service := newCommerce(t)
			d, ok := service.data.(*orders)
			if !ok {
				t.Fatalf("orders data is %T", service.data)
			}
			var reset *httptest.ResponseRecorder
			var once sync.Once
			outside := d.outside
			d.outside = func(ctx context.Context, call func(context.Context)) {
				outside(ctx, func(ctx context.Context) {
					call(ctx)
					once.Do(func() { reset = controlAnswer(service, http.MethodPost, "/reset") })
				})
			}
			w := tc.call(service)
			if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inventory_unavailable") {
				t.Fatalf("request whose outside call overlapped a reset: %d %s", w.Code, w.Body)
			}
			if reset == nil {
				t.Fatal("the request never waited outside the lock")
			}
			if reset.Code != http.StatusOK {
				t.Fatalf("reset: %d %s", reset.Code, reset.Body)
			}
			d.locked(func() {
				if len(d.list) != d.seeded {
					t.Errorf("orders after reset: %d, want the seed's %d", len(d.list), d.seeded)
				}
				if d.wallets["cust-003"] != walletSeed {
					t.Errorf("cust-003 wallet after reset: %d, want %d", d.wallets["cust-003"], walletSeed)
				}
			})
		})
	}
}

// A checkout that waited for its key's placement while a reset replaced the
// data is refused: it never charges the wallet the reset seeded.
func TestWaitingCheckoutStopsAtReset(t *testing.T) {
	t.Parallel()
	_, service := newCommerce(t)
	d, ok := service.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", service.data)
	}
	key := "reset-wait-check-01"
	placed := make(chan struct{})
	d.locked(func() {
		d.placing["cust-003:"+key] = placed
	})
	waiting := make(chan struct{})
	var once sync.Once
	outside := d.outside
	d.outside = func(ctx context.Context, call func(context.Context)) {
		outside(ctx, func(ctx context.Context) {
			once.Do(func() { close(waiting) })
			call(ctx)
		})
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serviceRequest(service, fixture{method: http.MethodPost, path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: key})
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the checkout never waited for the placement")
	}
	if w := controlAnswer(service, http.MethodPost, "/reset"); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	close(placed)
	var w *httptest.ResponseRecorder
	select {
	case w = <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("the checkout never answered")
	}
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inventory_unavailable") {
		t.Fatalf("checkout that waited across a reset: %d %s", w.Code, w.Body)
	}
	d.locked(func() {
		if len(d.list) != d.seeded {
			t.Errorf("orders after reset: %d, want the seed's %d", len(d.list), d.seeded)
		}
		if d.wallets["cust-003"] != walletSeed {
			t.Errorf("cust-003 wallet after reset: %d, want %d", d.wallets["cust-003"], walletSeed)
		}
	})
}
