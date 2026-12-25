// A failed call between services leaves one line with its cause in the
// caller's log, whatever the client is told, and an outage does not flood the log.

package services

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

// faultLine is what a test reads of one line about a failed call.
type faultLine struct {
	Call   string `json:"call"`
	Cause  string `json:"cause"`
	Status int    `json:"status"`
}

// faultLines decodes the lines about call in record.
func faultLines(t *testing.T, record, call string) []faultLine {
	t.Helper()
	var found []faultLine
	for line := range strings.Lines(record) {
		var entry faultLine
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if entry.Call == call {
			found = append(found, entry)
		}
	}
	return found
}

// lineLog keeps a service's log while its workers still write to it.
type lineLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lineLog) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(line)
}

func (l *lineLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// answering is an Inventory that answers every call with status and body.
func answering(status int, body string) atOnce {
	return func(r *http.Request) (*http.Response, error) {
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Request: r, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

// faultyOrders is Orders beside inventory, with its log and its service key.
func faultyOrders(t *testing.T, inventory atOnce) (*Service, *orders, *lineLog, string) {
	t.Helper()
	var record lineLog
	keys := testKeys("orders")
	service := newService(t, Config{Name: "orders", Keys: keys, InventoryURL: unusedOrders, Log: slog.New(slog.NewJSONHandler(&record, nil))})
	d, ok := service.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", service.data)
	}
	d.inventory.http.Transport = inventory
	return service, d, &record, string(keys["orders"])
}

func TestCheckoutFailureLeavesItsCause(t *testing.T) {
	t.Parallel()
	checkout := fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER"}
	for _, tc := range []struct {
		name      string
		inventory atOnce
		cause     string
		status    int
	}{
		{"hangs", func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}, "time limit", 0},
		{"unreachable", func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }, "no answer", 0},
		{"key", answering(http.StatusUnauthorized, "{}"), "refused key", http.StatusUnauthorized},
		{"broken", answering(http.StatusInternalServerError, "{}"), "server error", http.StatusInternalServerError},
		{"shape", answering(http.StatusOK, "{}"), "wrong answer", http.StatusOK},
		{"problem", answering(http.StatusConflict, "[]"), "wrong answer", http.StatusConflict},
		{"owner", answering(http.StatusConflict, `{"error":"`+ownerReplaced+`"}`), "wrong answer", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				service, _, record, key := faultyOrders(t, tc.inventory)
				checkouts := func(n int) {
					for range n {
						if w := serviceRequest(service, checkout); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inventory_unavailable") {
							t.Fatalf("checkout answered %d %s", w.Code, w.Body)
						}
					}
					synctest.Wait()
				}
				checkouts(3)
				lines := faultLines(t, record.String(), "reserve")
				if len(lines) != 1 || lines[0].Cause != tc.cause || lines[0].Status != tc.status {
					t.Fatalf("three failed checkouts left %+v, want one line: %s, status %d", lines, tc.cause, tc.status)
				}
				synctest.Sleep(faultPause)
				checkouts(1)
				if lines = faultLines(t, record.String(), "reserve"); len(lines) != 2 {
					t.Fatalf("a failure after %v left %d lines in all, want 2", faultPause, len(lines))
				}
				if text := record.String(); strings.Contains(text, key) || strings.Contains(text, reservationPrefix) {
					t.Fatalf("the log holds the service key or a reservation key: %s", text)
				}
			})
		})
	}
}

func TestEveryInventoryCallLeavesItsFailure(t *testing.T) {
	t.Parallel()
	quote := func(s *Service, _ *orders) {
		serviceRequest(s, fixture{method: "GET", path: "/orders/quote?merchant=MER-005", subject: "cust-003", roles: "CUSTOMER"})
	}
	release := func(_ *Service, d *orders) { d.locked(func() { d.pend("held") }) }
	for _, tc := range []struct {
		call   string
		status int
		act    func(*Service, *orders)
	}{
		{"quote", http.StatusUnauthorized, quote},
		{"quote", http.StatusOK, quote},
		{"release", http.StatusUnauthorized, release},
		{"release", http.StatusOK, release},
		{"reconcile", http.StatusUnauthorized, func(s *Service, _ *orders) { s.start() }},
		{"commit", http.StatusUnauthorized, func(s *Service, d *orders) {
			rider, id := "rider-01", d.list[0].ID
			d.locked(func() {
				d.list[0].Status, d.list[0].Rider = orderPicked, &rider
				d.reservations[id] = "held"
			})
			serviceRequest(s, fixture{method: "POST", path: "/orders/deliver/" + id, subject: rider, roles: "RIDER"})
		}},
	} {
		t.Run(tc.call+" "+http.StatusText(tc.status), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				service, d, record, _ := faultyOrders(t, answering(tc.status, "{}"))
				tc.act(service, d)
				synctest.Sleep(releaseTick)
				synctest.Wait()
				if lines := faultLines(t, record.String(), tc.call); len(lines) != 1 || lines[0].Status != tc.status {
					t.Fatalf("a failed %s left %+v, want one line with status %d", tc.call, lines, tc.status)
				}
			})
		})
	}
}

func TestQuoteFailsAsCheckoutDoes(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]int{
		http.StatusUnauthorized: http.StatusServiceUnavailable,
		http.StatusNotFound:     http.StatusNotFound,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			service, _, _, _ := faultyOrders(t, answering(status, "{}"))
			w := serviceRequest(service, fixture{method: "GET", path: "/orders/quote?merchant=MER-005", subject: "cust-003", roles: "CUSTOMER"})
			if w.Code != want || (want == http.StatusServiceUnavailable) != strings.Contains(w.Body.String(), "inventory_unavailable") {
				t.Fatalf("a quote answered %d %s, want %d", w.Code, w.Body, want)
			}
		})
	}
}

func TestSupportLeavesTheFailureOfOrders(t *testing.T) {
	t.Parallel()
	for status, cause := range map[int]string{http.StatusUnauthorized: "refused key", http.StatusOK: "wrong answer", http.StatusNotFound: ""} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			var record lineLog
			service := newService(t, Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders, Log: slog.New(slog.NewJSONHandler(&record, nil))})
			d, ok := service.data.(*support)
			if !ok {
				t.Fatalf("support data is %T", service.data)
			}
			d.orders.http.Transport = answering(status, "{}")
			serviceRequest(service, fixture{method: "POST", path: "/support/tickets", body: `{"subject":"Question","message":"Hello","order":"ORD-1002"}`, subject: "cust-002", roles: "CUSTOMER"})
			lines := faultLines(t, record.String(), "order")
			// An unknown order is an answer, not a failure.
			if cause == "" && len(lines) == 0 {
				return
			}
			if len(lines) != 1 || lines[0].Cause != cause {
				t.Fatalf("Orders answering %d left %+v, want the cause %q", status, lines, cause)
			}
		})
	}
}

func TestCancelledCheckoutIsNoInventoryFailure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		service, _, record, _ := faultyOrders(t, answering(http.StatusOK, `{"held":true,"known":true}`))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/orders", strings.NewReader(checkoutBody))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Gateway-Subject", "cust-003")
		r.Header.Set("X-Gateway-Roles", "CUSTOMER")
		w := httptest.NewRecorder()
		service.ServeHTTP(w, r)
		synctest.Wait()
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("a checkout its caller ended: %d %s", w.Code, w.Body)
		}
		if record.String() != "" {
			t.Fatalf("a checkout its caller ended left %s", record.String())
		}
	})
}
