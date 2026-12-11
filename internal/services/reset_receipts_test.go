// A reset clears a service's data and receipts as one step: a change that
// races a reset leaves both its effect and its receipt, or neither.

package services

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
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
