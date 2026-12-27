// The stop of a service with built-in protection: its background work goes on until
// the last guarded request has ended, and one bound covers them all.

package services

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

// stoppingOrders is a protected Orders with one checkout that waits for Inventory, and
// Inventory's answers in the test's hands.
type stoppingOrders struct {
	*Service
	data     *orders
	released chan string   // each reservation key that a release named
	reserve  chan struct{} // closed: the reservation of the checkout is refused
	settle   chan struct{} // closed: releases are answered
	answered chan int      // the checkout's status
}

func newStoppingOrders(t *testing.T) *stoppingOrders {
	t.Helper()
	stack := newProtectedStack(t)
	data, ok := stack.orders.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", stack.orders.data)
	}
	s := &stoppingOrders{Service: stack.orders, data: data, released: make(chan string, 16), reserve: make(chan struct{}), settle: make(chan struct{}), answered: make(chan int, 1)}
	reserving := make(chan struct{})
	data.inventory.http.Transport = atOnce(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodDelete {
			s.released <- strings.TrimPrefix(r.URL.Path, reservationPrefix)
			<-s.settle
			return held(r), nil
		}
		close(reserving)
		<-s.reserve
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})
	token := stack.login(t, "customer1@fetch.test")
	go func() {
		s.answered <- call(stack.orders, http.MethodPost, "/orders", checkoutBody, token, "Idempotency-Key", "stop-checkout-key").Code
	}()
	<-reserving
	return s
}

func TestStopKeepsTheWorkersOfARequestThatRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStoppingOrders(t)
		close(s.settle)
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			s.close()
		}()
		synctest.Wait()
		s.data.locked(func() { s.data.pend("due-now") })
		synctest.Wait()
		select {
		case key := <-s.released:
			if key != "due-now" {
				t.Errorf("released %q, want due-now", key)
			}
		default:
			t.Error("a release that came due beside a running request was not tried")
		}
		close(s.reserve)
		<-closed
		if s.closeError != nil {
			t.Error(s.closeError)
		}
		if status := <-s.answered; status != http.StatusServiceUnavailable {
			t.Errorf("the checkout got %d, want the 503 of its refused reservation", status)
		}
		if !s.data.stopped() {
			t.Error("the background work goes on after the stop")
		}
	})
}

func TestStopIsBoundedForRequestsAndWorkersTogether(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStoppingOrders(t)
		s.data.locked(func() { s.data.pend("stays") })
		<-s.released
		started := time.Now()
		s.close()
		if took := time.Since(started); took != 5*time.Second {
			t.Errorf("the stop took %v, want 5s", took)
		}
		if err := s.closeError; !errors.Is(err, errWorkers) || !errors.Is(err, guard.ErrIncomplete) {
			t.Errorf("the stop reported %v, want the request and the background work", err)
		}
		close(s.reserve)
		close(s.settle)
		<-s.answered
	})
}
