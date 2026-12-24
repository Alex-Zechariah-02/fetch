// Measurement tests: argument refusals, the demo's addresses, rotating
// conditions with each one's identity, refused answers and the latency summary.

package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

func TestMeasurementArgumentRefusals(t *testing.T) {
	cases := []struct {
		args []string
		want error
	}{
		{[]string{"-samples", "0"}, errArguments},
		{[]string{"-samples", strconv.Itoa(maxSamples + 1)}, errArguments},
		{[]string{"-account", "ops-01"}, errAccount},
		{[]string{"-account", "unknown"}, errAccount},
		{[]string{"-builtin-offset", "-2"}, errArguments},
		{[]string{"unexpected"}, errArguments},
	}
	for _, c := range cases {
		var output bytes.Buffer
		if err := run(c.args, &output); !errors.Is(err, c.want) || output.Len() != 0 {
			t.Errorf("invalid measurement emitted a result: %v (%v)", c.args, err)
		}
	}
}

func TestBuiltinOffsetMustDiffer(t *testing.T) {
	t.Setenv("EAT_PORT_OFFSET", "7")
	var output bytes.Buffer
	if err := run([]string{"-builtin-offset", "7"}, &output); !errors.Is(err, errSameOffset) {
		t.Fatalf("same offset: %v", err)
	}
}

// The gateway data address measure reaches is the demo's, as cmd/demo/main.go
// lists it; both take the services' addresses from services.Listeners.
func TestDemoAddressesMatch(t *testing.T) {
	parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "demo", "main.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	addresses := map[string]string{}
	ast.Inspect(parsed, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || len(spec.Names) != len(spec.Values) {
			return true
		}
		for i, name := range spec.Names {
			if name.Name == "dataListen" {
				addresses[name.Name] = literal(spec.Values[i])
			}
		}
		return true
	})
	for _, check := range []struct{ name, value string }{
		{"dataListen", dataBase},
	} {
		if addresses[check.name] != check.value {
			t.Errorf("cmd/demo/main.go %s is %q, want %q", check.name, addresses[check.name], check.value)
		}
	}
}

func TestApiAddressNamesAMissingService(t *testing.T) {
	t.Parallel()
	if _, err := apiAddress("missing-service", 0); !errors.Is(err, unknownService("missing-service")) {
		t.Errorf("an unknown service: %v, want an error that names it", err)
	}
	orders, found := services.ListenerOf("orders")
	if !found {
		t.Fatal("services has no orders listener")
	}
	if got, err := apiAddress("orders", 0); err != nil || got != orders.API {
		t.Errorf("orders at offset 0: %q, %v, want %q", got, err, orders.API)
	}
}

func TestPairedMeasurementChecksIdentityAndAnswers(t *testing.T) {
	// The handler runs on server goroutines; the lock orders its writes
	// before the test's reads.
	var lock sync.Mutex
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/"), "/orders/wallet")
		lock.Lock()
		calls = append(calls, name)
		lock.Unlock()
		if name == "direct" {
			if r.Header.Get("Authorization") != "" || r.Header.Get("X-Gateway-Subject") != "cust-001" || r.Header.Get("X-Gateway-Roles") != "CUSTOMER" {
				t.Error("direct baseline identity incorrect")
			}
		} else {
			if r.Header.Get("Authorization") != "Bearer token-"+name || r.Header.Get("X-Gateway-Subject") != "" {
				t.Error("protected measurement forged identity or used another stack's token")
			}
			w.Header().Set("X-Request-Id", "synthetic-reference")
		}
		w.Header().Set("X-Service", "orders")
		if _, err := w.Write([]byte(`{"balance_sen":10000}`)); err != nil {
			t.Error(err)
			return
		}
	}))
	defer server.Close()
	conditions := []condition{{"direct", server.URL + "/direct", ""}, {"builtin", server.URL + "/builtin", "token-builtin"}, {"gateway", server.URL + "/gateway", "token-gateway"}}
	result, err := measure(server.Client(), conditions, "cust-001", 3)
	lock.Lock()
	defer lock.Unlock()
	if err != nil || result.Samples != 3 || len(calls) != 3*(3+warmupRounds) {
		t.Fatalf("rotating counts %d: %v", len(calls), err)
	}
	// Each round starts with the next condition, so none always goes first.
	for round, first := range []string{"direct", "builtin", "gateway", "direct"} {
		if calls[round*3] != first {
			t.Fatalf("round %d started with %s, want %s", round, calls[round*3], first)
		}
	}
	if len(result.DirectSamplesMS) != 3 || len(result.BuiltinSamplesMS) != 3 || len(result.GatewaySamplesMS) != 3 {
		t.Fatal("raw observations missing from the reproducible result")
	}
	if result.Direct.MeanMS <= 0 || result.Builtin.P95MS <= 0 || result.Gateway.P95MS <= 0 {
		t.Fatal("measurement did not time complete responses")
	}
}

func TestMeasurementRefusesIncompleteOrNonEquivalentAnswers(t *testing.T) {
	for _, body := range []string{`{"balance_sen":9000}`, `{}`, `{"balance_sen":10000,"unexpected":1}`, `{"balance_sen":10000}` + strings.Repeat(" ", walletLimit)} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Service", "orders")
			if strings.HasPrefix(r.URL.Path, "/direct") {
				if _, err := w.Write([]byte(`{"balance_sen":10000}`)); err != nil {
					t.Error(err)
				}
				return
			}
			w.Header().Set("X-Request-Id", "synthetic-reference")
			if _, err := w.Write([]byte(body)); err != nil {
				t.Error(err)
				return
			}
		}))
		_, err := measure(server.Client(), pair(server.URL), "cust-001", 1)
		server.Close()
		if err == nil {
			t.Error("measurement reported non-equivalent answers")
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }))
	defer server.Close()
	if _, err := measure(server.Client(), pair(server.URL), "cust-001", 1); err == nil {
		t.Fatal("rate refusal emitted a latency result")
	}
}

// A wallet that every condition of a round answers alike but that changes
// between rounds is not the same successful wallet, so nothing is emitted.
func TestMeasurementRefusesAWalletThatChangesBetweenRounds(t *testing.T) {
	var lock sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		round := calls / 2
		calls++
		lock.Unlock()
		w.Header().Set("X-Service", "orders")
		if !strings.HasPrefix(r.URL.Path, "/direct") {
			w.Header().Set("X-Request-Id", "synthetic-reference")
		}
		if _, err := fmt.Fprintf(w, `{"balance_sen":%d}`, 10000+round); err != nil {
			t.Error(err)
			return
		}
	}))
	defer server.Close()
	if _, err := measure(server.Client(), pair(server.URL), "cust-001", 2); err == nil {
		t.Fatal("a wallet that changed between rounds was measured as one answer")
	}
}

func TestNearestRankLatencySummary(t *testing.T) {
	s := summarize([]float64{5, 1, 4, 2, 3})
	if s.MeanMS != 3 || s.P50MS != 3 || s.P95MS != 5 {
		t.Fatalf("nearest-rank summary: %+v", s)
	}
}

func pair(origin string) []condition {
	return []condition{{"direct", origin + "/direct", ""}, {"gateway", origin + "/gateway", "synthetic-test-token"}}
}

func literal(expr ast.Expr) string {
	basic, ok := expr.(*ast.BasicLit)
	if !ok {
		return ""
	}
	text, err := strconv.Unquote(basic.Value)
	if err != nil {
		return ""
	}
	return text
}

// A sign-in answered with another account's profile fails, so one
// measurement never compares two wallets under one account's label.
func TestLoginRefusesAnotherAccountsProfile(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"token":"t","expires_at":"2099-01-01T00:00:00Z","user":{"email":"customer2@fetch.test"}}`)); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	if _, err := login(server.Client(), server.URL, "customer1@fetch.test"); err == nil {
		t.Fatal("a reply for another account gave a token")
	}
	if _, err := login(server.Client(), server.URL, "customer2@fetch.test"); err != nil {
		t.Fatalf("a reply for the account itself: %v", err)
	}
}

// The warm-up rounds and the largest -samples value read the wallet once
// each per condition. Over the operation's count for one account, the gateway
// refuses a read, and the run ends without a measurement.
func TestSamplesFitTheWalletQuota(t *testing.T) {
	t.Parallel()
	quota, found := 0, false
	for _, operation := range services.Operations() {
		if operation.ID == "orders.wallet" {
			quota, found = operation.Count, true
		}
	}
	if !found {
		t.Fatal("services.Operations has no orders.wallet")
	}
	if warmupRounds+maxSamples > quota {
		t.Errorf("warmupRounds + maxSamples = %d requests, over the wallet's %d", warmupRounds+maxSamples, quota)
	}
}
