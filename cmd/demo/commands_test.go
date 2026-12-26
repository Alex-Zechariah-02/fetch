// Operator commands: reset tries every service and names each failure, the
// image's health check needs an HTTP answer from each service, a sign-in
// failure says which check failed, -h is not a failure, and a Fetch host
// without a gateway does not offer the shop.

package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestResetTriesEveryService(t *testing.T) {
	t.Parallel()
	var reached atomic.Int32
	answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		// A read of the state answers like a reset and restores nothing.
		if r.Method != http.MethodPost || r.URL.Path != "/reset" || r.Header.Get("Authorization") != "Bearer s" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeAnswer(t, w, fmt.Sprintf(`{"service":"second","sha256":"%s"}`, strings.Repeat("ab", 32)))
	}))
	defer answering.Close()
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer refusing.Close()
	services := []demoService{
		{name: "first", control: strings.TrimPrefix(refusing.URL, "http://")},
		{name: "second", control: strings.TrimPrefix(answering.URL, "http://")},
	}
	err := resetAll(answering.Client(), services, "s")
	var failure *resetError
	if err == nil || !errors.As(err, &failure) || len(failure.services) != 1 || failure.services[0] != "first" || reached.Load() != 1 {
		t.Fatalf("reset after a failure: %v, second reached %d times", err, reached.Load())
	}
}

// Orders releases its reservations at Inventory when it is reset, so Orders
// is reset first and Inventory's reset then clears those calls.
func TestResetRestoresCallersFirst(t *testing.T) {
	t.Parallel()
	order := resetOrder(resolved.services)
	position := map[string]int{}
	for i, service := range order {
		position[service.name] = i
	}
	if len(order) != len(resolved.services) || position["orders"] > position["inventory"] {
		t.Fatalf("reset order %v restores Inventory before Orders", order)
	}
}

func TestHealthNeedsAnHTTPAnswer(t *testing.T) {
	t.Parallel()
	var status atomic.Int32
	status.Store(http.StatusUnauthorized)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Service", "orders")
		w.WriteHeader(int(status.Load()))
	}))
	defer service.Close()
	address := strings.TrimPrefix(service.URL, "http://")
	if err := answers(service.Client(), demoService{name: "orders", control: address}); err != nil {
		t.Fatalf("a serving control listener: %v", err)
	}
	if err := answers(service.Client(), demoService{name: "inventory", control: address}); err == nil {
		t.Fatal("another service's answer passed")
	}
	for _, other := range []int{http.StatusOK, http.StatusForbidden, http.StatusInternalServerError} {
		status.Store(int32(other))
		if err := answers(service.Client(), demoService{name: "orders", control: address}); err == nil {
			t.Errorf("status %d passed as the refusal of a request without the control secret", other)
		}
	}
}

func TestSignInFailureNamesTheCheck(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]error{
		`{"token":`: errUnreadableReply,
		`{"token":"","expires_at":"2026-11-19T00:00:00Z"}`:                                                    errIncompleteReply,
		`{"token":"t","expires_at":"2026-11-19T00:00:00Z","user":{},"session":"s"}`:                           errUnreadableReply,
		`{"token":"t","expires_at":"2026-11-19T00:00:00Z"}`:                                                   errIncompleteReply,
		`{"token":"t","expires_at":"2026-11-19T00:00:00Z","user":{"email":"b@fetch.test"}}`:                   errIncompleteReply,
		`{"token":"t","expires_at":"2026-11-19T00:00:00Z","user":{"email":"a@fetch.test"}}{"error":"failed"}`: errUnreadableReply,
		`{"token":"t","expires_at":"2026-11-19T00:00:00Z","user":{"email":"a@fetch.test"},"s3cret-name":1}`:   errUnreadableReply,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeAnswer(t, w, body)
		}))
		_, _, err := loginWithClient(server.Client(), server.URL, "a@fetch.test", "")
		server.Close()
		if !errors.Is(err, want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
}

func TestHelpIsNotAFailure(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	if code := exitCode(fmt.Errorf("parsing: %w", flag.ErrHelp), &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("-h: exit %d, %q", code, stderr.String())
	}
	if code := exitCode(fmt.Errorf("refused"), &stderr); code != 1 || !strings.Contains(stderr.String(), "refused") {
		t.Fatalf("failure: exit %d, %q", code, stderr.String())
	}
}

func TestHostBannerOffersTheShopOnlyBehindAGateway(t *testing.T) {
	t.Parallel()
	for checks, shop := range map[hostChecks]bool{gatewayChecks: true, noChecks: false, builtinChecks: false} {
		if got := strings.Contains(hostBanner(checks, "a", "b", "10.0.0.1:9506", "10.0.0.1"), "shop:"); got != shop {
			t.Errorf("checks %d: shop line %v, want %v", checks, got, shop)
		}
	}
}
