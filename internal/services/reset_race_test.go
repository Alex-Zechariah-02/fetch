// Reset regressions force requests on either side of the data and receipt reset.

package services

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestOrdersResetKeepsPostResetCheckoutReceipt(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	stock := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	entered := make(chan struct{})
	resume := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			close(entered)
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			}
		}
		stock.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	orders := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: server.URL})
	if w := testCheckout(orders, checkoutBody); w.Code != http.StatusCreated {
		t.Fatalf("checkout before reset: %d %s", w.Code, w.Body)
	}
	reset := make(chan *httptest.ResponseRecorder, 1)
	go func() { reset <- controlAnswer(orders, http.MethodPost, "/reset") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("reset did not try to release the old reservation")
	}
	created := testCheckout(orders, checkoutBody)
	close(resume)
	if w := <-reset; w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if created.Code != http.StatusCreated {
		t.Fatalf("checkout while reset released its old reservations: %d %s", created.Code, created.Body)
	}
	if got := receiptsOf(orders, "/orders")[http.StatusCreated]; got != 1 {
		t.Fatalf("Orders reset erased the receipt of a surviving checkout: got %d created receipts, want 1", got)
	}
}

type waitingBody struct {
	io.Reader
	started chan struct{}
}

func (b waitingBody) Read(p []byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	return b.Reader.Read(p)
}

func TestRefusalAfterBodyReadBelongsToArrivalReset(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "inventory", Keys: newSecrets().keys("inventory"), Measure: true})
	reader, writer := io.Pipe()
	t.Cleanup(func() {
		if err := reader.Close(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("reader close: %v", err)
		}
	})
	t.Cleanup(func() {
		if err := writer.Close(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("writer close: %v", err)
		}
	})
	reading := make(chan struct{})
	r := httptest.NewRequest(http.MethodPatch, "/inventory/stock/ITM-501", waitingBody{Reader: reader, started: reading})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		answered <- w
	}()
	select {
	case <-reading:
	case <-time.After(5 * time.Second):
		t.Fatal("request body read never started")
	}
	if w := controlAnswer(s, http.MethodPost, "/reset"); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if _, err := io.WriteString(writer, strings.Repeat("x", int(s.bodyCap)+1)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("writer close: %v", err)
	}
	if w := <-answered; w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request: %d %s", w.Code, w.Body)
	}
	w := controlAnswer(s, http.MethodGet, "/receipts")
	var got counts
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Total != 0 {
		t.Fatalf("pre-reset request refusal counted after reset: %d %s", w.Code, w.Body)
	}
}

func controlAnswer(s *Service, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	secrets := newSecrets()
	s.Control(secrets.control).ServeHTTP(w, controlRequestWith(secrets.control, method, path))
	return w
}

func testCheckout(s *Service, body string) *httptest.ResponseRecorder {
	return serviceRequest(s, fixture{method: http.MethodPost, path: "/orders", body: body, subject: "cust-003", roles: "CUSTOMER"})
}
