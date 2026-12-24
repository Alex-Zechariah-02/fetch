// A service that never serves starts no work: when Bind fails after New,
// Orders never names itself to Inventory, so the running process keeps its
// reservations.

package services

import (
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestFailedBindStartsNoReconcile(t *testing.T) {
	t.Parallel()
	// The occupied listener opens outside the bubble: it holds a real
	// address that the in-bubble Bind must fail to take.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		service := newService(t, Config{Name: "orders", Keys: newSecrets().keys("orders"), InventoryURL: unusedOrders})
		d, ok := service.data.(*orders)
		if !ok {
			t.Fatalf("orders data is %T", service.data)
		}
		d.inventory.http.Transport = atOnce(func(*http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, errors.New("no Inventory in this test")
		})
		if _, err := Bind(service, taken.Addr().String(), "127.0.0.1:0", Ingress{}); err == nil {
			t.Fatal("Bind on an address another listener holds succeeded")
		}
		synctest.Wait()
		service.close()
		if n := calls.Load(); n != 0 {
			t.Fatalf("a service that never served asked Inventory to reconcile %d times", n)
		}
	})
}
