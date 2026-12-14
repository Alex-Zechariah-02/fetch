// A service that never serves starts no work: when Bind fails after New,
// Orders never names itself to Inventory, so the running process keeps its
// reservations.

package services

import (
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestFailedBindStartsNoReconcile(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	called := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/internal/reservations/reconcile" {
			calls.Add(1)
			select {
			case called <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	service, err := New(t.Context(), Config{Name: "orders", Keys: newSecrets().keys("orders"), InventoryURL: server.URL, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.close)
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	if _, err := Bind(service, taken.Addr().String(), "127.0.0.1:0", Ingress{}); err == nil {
		t.Fatal("Bind on an address another listener holds succeeded")
	}
	service.close()
	select {
	case <-called:
		t.Fatalf("a service that never served asked Inventory to reconcile %d times", calls.Load())
	case <-time.After(time.Second):
	}
}
