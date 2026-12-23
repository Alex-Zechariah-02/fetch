// A reset clears a service's data and receipts as one step: a change that
// races a reset leaves both its effect and its receipt, or neither.

package services

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestResetClearsDataAndReceiptsTogether(t *testing.T) {
	secrets := newSecrets()
	s := newService(t, Config{Name: "support", Keys: secrets.keys("support"), OrdersURL: unusedOrders})
	d, ok := s.data.(*support)
	if !ok {
		t.Fatalf("support data is %T", s.data)
	}
	control := s.Control(secrets.control)
	for round := range 3000 {
		var wg sync.WaitGroup
		wg.Go(func() {
			serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: `{"subject":"Question","message":"Hello"}`, subject: "cust-001", roles: "CUSTOMER"})
		})
		recorder := httptest.NewRecorder()
		wg.Go(func() {
			control.ServeHTTP(recorder, controlRequestWith(secrets.control, "POST", "/reset"))
		})
		wg.Wait()
		if recorder.Code != http.StatusOK {
			t.Fatalf("reset: %d", recorder.Code)
		}
		receipts, _ := s.kept()
		created := 0
		for _, receipt := range receipts {
			if receipt.Method == http.MethodPost && receipt.Status == http.StatusCreated {
				created++
			}
		}
		s.mu.RLock()
		opened := len(d.tickets) - 1
		s.mu.RUnlock()
		if created != opened {
			t.Fatalf("round %d: %d ticket receipts for %d tickets after a reset", round, created, opened)
		}
	}
}

// A cancellation that holds its release to Inventory across a reset was
// answered under the old data: its receipt is dropped with that data.
func TestResetDuringCancelKeepsNoReceipt(t *testing.T) {
	t.Parallel()
	// The stand-in Inventory holds every release until answer closes.
	calls := make(chan string, 4)
	answer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, found := strings.CutPrefix(r.URL.Path, "/internal/reservations/")
		if r.Method != http.MethodDelete || !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		calls <- key
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		answerReleased(t, w)
	}))
	t.Cleanup(server.Close)
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: server.URL})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.locked(func() { d.reservations["ORD-1001"] = "held-ORD-1001" })
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serviceRequest(s, fixture{method: http.MethodPost, path: "/orders/cancel/ORD-1001", subject: "cust-001", roles: "CUSTOMER"})
	}()
	select {
	case key := <-calls:
		if key != "held-ORD-1001" {
			t.Fatalf("the cancellation released %q, want held-ORD-1001", key)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancellation never called Inventory")
	}
	reset := make(chan *httptest.ResponseRecorder, 1)
	go func() { reset <- controlAnswer(s, http.MethodPost, "/reset") }()
	// The reset settles the release the cancellation holds open.
	select {
	case <-calls:
	case <-time.After(5 * time.Second):
		t.Fatal("the reset did not release the old reservation")
	}
	close(answer)
	var w *httptest.ResponseRecorder
	select {
	case w = <-answered:
	case <-time.After(5 * time.Second):
		t.Fatal("the cancellation never answered")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("cancellation: %d %s", w.Code, w.Body)
	}
	select {
	case w = <-reset:
	case <-time.After(5 * time.Second):
		t.Fatal("the reset never answered")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if receipts, _ := s.kept(); len(receipts) != 0 {
		t.Fatalf("receipts after a reset overlapping a cancellation: %v", receipts)
	}
}
