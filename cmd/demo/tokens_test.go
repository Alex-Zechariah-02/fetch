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
	"sync/atomic"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// lasting gives every account's token the same life.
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

func TestSignAllSendsNoSignInAfterARefusal(t *testing.T) {
	t.Parallel()
	var everyone []*signer
	for n := range 9 {
		everyone = append(everyone, &signer{ID: fmt.Sprintf("s%d", n), email: fmt.Sprintf("s%d@fetch.test", n)})
	}
	// The first eight sign-ins are held until all eight arrived; then s0 is
	// refused while the other seven stay held, so every worker is busy.
	var arrived atomic.Int32
	all := make(chan struct{})
	release := make(chan struct{})
	late := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Email string }
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "refused", http.StatusBadRequest)
			return
		}
		if body.Email == everyone[8].email {
			close(late)
		} else if arrived.Add(1) == 8 {
			close(all)
		}
		<-all
		if body.Email == everyone[0].email {
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		<-release
		if err := json.NewEncoder(w).Encode(map[string]any{"token": "t", "expires_at": time.Now().Add(maxTokenTTL), "user": map[string]string{"email": body.Email}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	read := make(chan struct{})
	client := server.Client()
	client.Transport = refusalWatch{RoundTripper: client.Transport, read: sync.OnceFunc(func() { close(read) })}
	result := make(chan error, 1)
	go func() {
		_, err := signAll(client, server.URL, everyone)
		result <- err
	}()
	// The refused worker records the refusal once it has closed the reply. The
	// other seven stay held a second longer, so that worker, the only free one,
	// takes sign-in nine before them and must skip it.
	<-read
	select {
	case <-late:
	case <-time.After(time.Second):
	}
	close(release)
	var failure signFailure
	if err := <-result; err == nil || !errors.As(err, &failure) || failure.id != "s0" {
		t.Fatalf("a refused sign-in did not fail the file: %v", err)
	}
	// signAll has returned, so each sign-in it sent has reached the server,
	// one sent after the refusal however late.
	select {
	case <-late:
		t.Error("a sign-in was sent after another was refused")
	default:
	}
}

// refusalWatch calls read once the client closes a refused (403) reply.
type refusalWatch struct {
	http.RoundTripper
	read func()
}

func (w refusalWatch) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := w.RoundTripper.RoundTrip(r)
	if err == nil && response.StatusCode == http.StatusForbidden {
		response.Body = closeWatch{ReadCloser: response.Body, closed: w.read}
	}
	return response, err
}

// closeWatch is a reply body that calls closed after it is closed.
type closeWatch struct {
	io.ReadCloser
	closed func()
}

func (c closeWatch) Close() error {
	err := c.ReadCloser.Close()
	c.closed()
	return err
}
