// Sign-ins hash outside the service lock in bounded slots: a sign-in without a
// free slot is refused after its wait, and a cancelled one takes no slot.

package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// With every hashing slot taken, a sign-in is refused 503 with Retry-After
// once its wait ends, and the lock is free meanwhile.
func TestSignInBusyRefused(t *testing.T) {
	s, _, _ := accountService(t)
	d, ok := s.data.(*accounts)
	if !ok {
		t.Fatalf("accounts data is %T", s.data)
	}
	for range cap(d.hashing) {
		d.hashing <- struct{}{}
	}
	// started fires when the sign-in's hashing wait begins, the lock released.
	started := make(chan struct{})
	outside := d.outside
	d.outside = func(ctx context.Context, call func(context.Context)) {
		outside(ctx, func(ctx context.Context) {
			close(started)
			call(ctx)
		})
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: `{"email":"customer1@fetch.test","password":"FetchDemo2026!"}`})
	}()
	select {
	case <-started:
	case <-time.After(hashWait):
		t.Fatal("the sign-in never waited for a hashing slot")
	}
	read := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		read <- serviceRequest(s, fixture{method: "GET", path: "/accounts/me", subject: "cust-001", roles: "CUSTOMER"})
	}()
	select {
	case w := <-read:
		if w.Code != http.StatusOK {
			t.Fatalf("a profile read during a sign-in's wait: %d", w.Code)
		}
	case <-time.After(hashWait / 2):
		t.Fatal("a profile read waited out a sign-in's hashing wait")
	}
	w := <-done
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "accounts_busy") {
		t.Fatalf("sign-in with no slot: %d %q %s", w.Code, w.Header().Get("Retry-After"), w.Body)
	}
}

// A sign-in whose caller already left is answered 499 without taking a
// hashing slot, and never reported as busy.
func TestSignInCancelledSkipsHashing(t *testing.T) {
	t.Parallel()
	s, _, _ := accountService(t)
	d, ok := s.data.(*accounts)
	if !ok {
		t.Fatalf("accounts data is %T", s.data)
	}
	// Unbuffered, so the goroutine below sees each taking of a slot and gives
	// the slot back.
	slots := make(chan struct{})
	d.hashing = slots
	taken := 0
	stop := make(chan struct{})
	counted := make(chan struct{})
	go func() {
		defer close(counted)
		for {
			select {
			case <-slots:
				taken++
				slots <- struct{}{}
			case <-stop:
				return
			}
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 {
		r := httptest.NewRequest(http.MethodPost, "/accounts/login", strings.NewReader(`{"email":"customer1@fetch.test","password":"FetchDemo2026!"}`)).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 499 || !strings.Contains(w.Body.String(), "request_cancelled") {
			t.Errorf("sign-in for a cancelled caller: %d %s", w.Code, w.Body)
		}
	}
	close(stop)
	<-counted
	if taken != 0 {
		t.Errorf("sign-ins of a cancelled caller took a hashing slot %d times, want none", taken)
	}
}
