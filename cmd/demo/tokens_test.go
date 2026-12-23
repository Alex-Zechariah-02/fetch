// Demo tokens: every measurement account signs in once, from loopback with
// its own visitor address, over TLS with the gateway's client certificate,
// and a server certificate from another CA is refused.

package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

func lasting(life time.Duration) func(string) time.Duration {
	return func(string) time.Duration { return life }
}

// accountsServer is a stand-in Accounts over TLS that admits only clients
// with a certificate of folder's CA, records each sign-in's visitor, and
// issues tokens that expire after life.
func accountsServer(t *testing.T, folder string, visitors *sync.Map, life func(email string) time.Duration) *httptest.Server {
	t.Helper()
	certificate, err := tls.LoadX509KeyPair(filepath.Join(folder, serverCertFile), filepath.Join(folder, serverKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	authority, err := os.ReadFile(filepath.Join(folder, caFile))
	if err != nil {
		t.Fatal(err)
	}
	clients := x509.NewCertPool()
	if !clients.AppendCertsFromPEM(authority) {
		t.Fatalf("%s holds no certificate", filepath.Join(folder, caFile))
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Email string }
		if r.URL.Path != "/accounts/login" || json.NewDecoder(r.Body).Decode(&body) != nil || !strings.HasPrefix(r.RemoteAddr, localProxyAddress+":") {
			http.Error(w, "refused", http.StatusBadRequest)
			return
		}
		if _, again := visitors.LoadOrStore(r.Header.Get("X-Forwarded-For"), body.Email); again {
			http.Error(w, "visitor reused", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"token": "t-" + body.Email, "expires_at": time.Now().Add(life(body.Email)), "user": map[string]string{"email": body.Email}}); err != nil {
			t.Error(err)
		}
	}))
	// The refused handshakes of the other-CA case are expected; they are not logged.
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients}
	trace(t, server)
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

// checkCustomers fails the test unless customers lists the first count
// measurement customers in order, load-1000 skipped.
func checkCustomers(t *testing.T, customers []signer, count int) {
	t.Helper()
	if len(customers) != count {
		t.Fatalf("customers: %d", len(customers))
	}
	for i, customer := range customers {
		n := i + 1
		if n >= limited {
			n++
		}
		if want := fmt.Sprintf("load-%04d", n); customer.ID != want {
			t.Fatalf("customer %d: %s, want %s", i, customer.ID, want)
		}
	}
}

func TestTokensSignEveryAccountOnce(t *testing.T) {
	t.Parallel()
	root := writeDeployment(t, "host")
	var visitors sync.Map
	server := accountsServer(t, filepath.Join(root, "fetch"), &visitors, lasting(maxTokenTTL))
	out := filepath.Join(t.TempDir(), "tokens.json")
	address := strings.TrimPrefix(server.URL, "https://")
	start := time.Now()
	if err := refusal(t, tokens([]string{"-accounts", address, "-certs", filepath.Join(root, "gateway"), "-out", out})); err != nil {
		t.Fatal(err)
	}
	finish := time.Now()
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var file tokenFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	// Customer 999 (index 998) is load-0999 and the next is load-1001: load-1000 is the limited account only.
	checkCustomers(t, file.Customers, services.LoadAccounts-1)
	if file.Customers[0].Token != "t-load0001@fetch.test" {
		t.Fatalf("first token %s", file.Customers[0].Token)
	}
	if file.Limited.ID != "load-1000" || file.Limited.Token != "t-load1000@fetch.test" || len(file.Merchants) != 2 || file.Merchants[0].Merchant != "MER-005" || file.Merchants[0].Token == "" {
		t.Fatalf("limited %s, %d merchants", file.Limited.ID, len(file.Merchants))
	}
	count := 0
	visitors.Range(func(any, any) bool { count++; return true })
	if count != services.LoadAccounts+2 {
		t.Fatalf("%d visitors for %d sign-ins", count, services.LoadAccounts+2)
	}
	// load-1000 signs in first, then the customers in order: the 257th sign-in carries into the third byte.
	for visitor, want := range map[string]string{"198.18.0.0": "load1000@fetch.test", "198.18.0.1": "load0001@fetch.test", "198.18.1.0": "load0256@fetch.test"} {
		if email, _ := visitors.Load(visitor); email != want {
			t.Errorf("visitor %s signed in %v, want %s", visitor, email, want)
		}
	}
	if file.Expires.Before(start.Add(maxTokenTTL)) || file.Expires.After(finish.Add(maxTokenTTL)) {
		t.Fatalf("expiry %s outside the sign-in window", file.Expires)
	}
	// The token file is new: an existing one is never replaced.
	if err := refusal(t, tokens([]string{"-accounts", address, "-certs", filepath.Join(root, "gateway"), "-out", out, "-customers", "1"})); err == nil || !errors.Is(err, errTokenExists) {
		t.Fatalf("existing token file: %v", err)
	}
	if after, err := os.ReadFile(out); err != nil || string(after) != string(data) {
		t.Fatal("a refused run changed the token file")
	}
	// Fetch's certificate must name the address (or -name): another name is refused.
	err = refusal(t, tokens([]string{"-accounts", address, "-certs", filepath.Join(root, "gateway"), "-out", filepath.Join(t.TempDir(), "n.json"), "-customers", "1", "-name", "127.0.0.9"}))
	var host x509.HostnameError
	if err == nil || !errors.As(err, &host) || host.Host != "127.0.0.9" {
		t.Fatalf("certificate for another name: %v", err)
	}
	// A run that needs fewer customers signs in only the first ones, still
	// skipping load-1000.
	few := measurementSigners(1000)
	checkCustomers(t, few.Customers, 1000)
	if few.Limited.ID != "load-1000" {
		t.Fatalf("limited %s", few.Limited.ID)
	}
	if err := refusal(t, tokens([]string{"-accounts", address, "-certs", filepath.Join(root, "gateway"), "-out", filepath.Join(t.TempDir(), "zero.json"), "-customers", "0"})); err == nil || !errors.Is(err, errTokensUsage) {
		t.Fatalf("zero customers: %v", err)
	}

	// A server whose certificate another CA issued is not Fetch's.
	other := accountsServer(t, filepath.Join(writeDeployment(t, "other"), "fetch"), &sync.Map{}, lasting(maxTokenTTL))
	err = refusal(t, tokens([]string{"-accounts", strings.TrimPrefix(other.URL, "https://"), "-certs", filepath.Join(root, "gateway"), "-out", filepath.Join(t.TempDir(), "x.json")}))
	var authority x509.UnknownAuthorityError
	if err == nil || !errors.As(err, &authority) {
		t.Fatalf("another CA's server: %v", err)
	}
}

func TestTokensRefuseAnExpiredSet(t *testing.T) {
	t.Parallel()
	root := writeDeployment(t, "host")
	// Only the first customer's token expires early: the file's expiry is the earliest of all.
	early := -time.Second
	life := func(email string) time.Duration {
		if email == "load0001@fetch.test" {
			return early
		}
		return maxTokenTTL
	}
	server := accountsServer(t, filepath.Join(root, "fetch"), &sync.Map{}, life)
	out := filepath.Join(t.TempDir(), "tokens.json")
	err := tokens([]string{"-accounts", strings.TrimPrefix(server.URL, "https://"), "-certs", filepath.Join(root, "gateway"), "-out", out, "-customers", "1"})
	if !errors.Is(err, errTokensExpired) {
		t.Fatalf("one expired token: %v", err)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an expired set was written: %v", err)
	}
	early = maxTokenTTL - 5*time.Minute
	// A fresh server: each sign-in uses its own visitor address once.
	server = accountsServer(t, filepath.Join(root, "fetch"), &sync.Map{}, life)
	start := time.Now()
	if err := tokens([]string{"-accounts", strings.TrimPrefix(server.URL, "https://"), "-certs", filepath.Join(root, "gateway"), "-out", out, "-customers", "2"}); err != nil {
		t.Fatal(err)
	}
	var file tokenFile
	if data, err := os.ReadFile(out); err != nil || json.Unmarshal(data, &file) != nil {
		t.Fatalf("token file: %v", err)
	}
	if file.Expires.Before(start.Add(early)) || file.Expires.After(time.Now().Add(early)) {
		t.Fatalf("expiry %s is not the first customer's", file.Expires)
	}
}
