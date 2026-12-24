// Built-in protection on real services: each control refuses before the
// handler runs (no receipt), tokens issued by the real Accounts pass, the
// blocked list changes through the control listener, rates and bodies are
// enforced, and the admission is in the security log when the answer leaves.

package services

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
	"github.com/go-jose/go-jose/v4"
)

// protectedStack is Accounts and Orders with built-in protection sharing one
// settings folder, as demo up -local runs them.
type protectedStack struct {
	accounts, orders *Service
	key              *rsa.PrivateKey
	dir              string
	secrets          secretSet
}

func newProtectedStack(t *testing.T) protectedStack {
	t.Helper()
	secrets := newSecrets()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(map[string]string{"kid": "fetch-test-a", "private_key_file": filepath.Join(dir, "issuer-key.pem")})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := json.Marshal([]guard.Key{{Kid: "fetch-test-a", PublicKeyFile: filepath.Join(dir, "issuer.pem")}})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		"issuer-key.pem":  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}),
		"issuer.pem":      pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}),
		"accounts.json":   settings,
		guard.KeysFile:    keys,
		guard.BlockedFile: []byte("[]"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	accounts, err := New(t.Context(), Config{Name: "accounts", Keys: secrets.keys("accounts"), SigningSettingsFile: filepath.Join(dir, "accounts.json"), Protection: dir})
	if err != nil {
		t.Fatal(err)
	}
	orders, err := New(t.Context(), Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: "http://127.0.0.1:1", Protection: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { accounts.guard.Close(); orders.guard.Close() })
	return protectedStack{accounts, orders, key, dir, secrets}
}

// call sends one request to s's API handler, optionally with a bearer token.
func call(s *Service, method, path, body, token string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	s.api().ServeHTTP(w, r)
	return w
}

// login signs in through the protected Accounts and returns its real token.
func (p protectedStack) login(t *testing.T, email string) string {
	t.Helper()
	w := call(p.accounts, "POST", "/accounts/login", `{"email":"`+email+`","password":"FetchDemo2026!"}`, "")
	var reply struct{ Token string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Token == "" {
		t.Fatalf("login through built-in protection: %d, token present %t", w.Code, reply.Token != "")
	}
	return reply.Token
}

// logged closes s's guard, which writes its queued records, and
// returns the security log lines that name request: a refusal's reason says
// which control refused it.
func (p protectedStack) logged(t *testing.T, s *Service, request string) string {
	t.Helper()
	if err := s.guard.Close(); err != nil {
		return "unreadable: " + err.Error()
	}
	log, err := os.ReadFile(filepath.Join(p.dir, guard.LogFile(s.name)))
	if err != nil {
		return "unreadable: " + err.Error()
	}
	var lines []string
	for line := range strings.SplitSeq(string(log), "\n") {
		if request != "" && strings.Contains(line, request) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, " | ")
}

// sign makes a token with claims and extra header members, signed by key.
func sign(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any, header map[jose.HeaderKey]any) string {
	t.Helper()
	options := (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kid)
	for name, value := range header {
		options = options.WithHeader(name, value)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, options)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	token, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestProtectionRefusesBeforeHandler(t *testing.T) {
	p := newProtectedStack(t)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	claims := func(change map[string]any) map[string]any {
		c := map[string]any{"iss": "fetch-accounts", "aud": "fetch-gateway", "sub": "cust-001", "roles": []string{"CUSTOMER"}, "nbf": now, "exp": now + 600}
		maps.Copy(c, change)
		return c
	}
	valid := sign(t, p.key, "fetch-test-a", claims(nil), nil)
	if w := call(p.orders, "GET", "/orders/wallet", "", valid); w.Code != http.StatusOK || w.Header().Get("X-Request-Id") == "" {
		t.Fatalf("a valid token was refused: %d %s; security log: %s", w.Code, w.Body, p.logged(t, p.orders, w.Header().Get("X-Request-Id")))
	}
	before := len(p.orders.recent.receipts)
	checkout := `{"merchant":"MER-001","items":[{"item":"ITM-001","quantity":0}],"address":{"line1":"1 Jalan","postcode":"50000","city":"KL","state":"Selangor"},"payment":"cash"}`
	for _, c := range []struct {
		name, method, path, body, token string
		headers                         []string
		status                          int
		code                            string
	}{
		{"no token", "GET", "/orders/wallet", "", "", nil, http.StatusUnauthorized, "unauthenticated"},
		{"identity headers only", "GET", "/orders/wallet", "", "", []string{"X-Gateway-Subject", "cust-001", "X-Gateway-Roles", "CUSTOMER"}, http.StatusUnauthorized, "unauthenticated"},
		{"another key", "GET", "/orders/wallet", "", sign(t, other, "fetch-test-a", claims(nil), nil), nil, http.StatusUnauthorized, "unauthenticated"},
		{"unknown key ID", "GET", "/orders/wallet", "", sign(t, p.key, "fetch-test-b", claims(nil), nil), nil, http.StatusUnauthorized, "unauthenticated"},
		{"expired past the 60 s leeway", "GET", "/orders/wallet", "", sign(t, p.key, "fetch-test-a", claims(map[string]any{"exp": now - 61}), nil), nil, http.StatusUnauthorized, "unauthenticated"},
		{"not yet valid", "GET", "/orders/wallet", "", sign(t, p.key, "fetch-test-a", claims(map[string]any{"nbf": now + 300}), nil), nil, http.StatusUnauthorized, "unauthenticated"},
		{"wrong audience", "GET", "/orders/wallet", "", sign(t, p.key, "fetch-test-a", claims(map[string]any{"aud": "orders"}), nil), nil, http.StatusUnauthorized, "unauthenticated"},
		{"wrong issuer", "GET", "/orders/wallet", "", sign(t, p.key, "fetch-test-a", claims(map[string]any{"iss": "elsewhere"}), nil), nil, http.StatusUnauthorized, "unauthenticated"},
		{"key URL header", "GET", "/orders/wallet", "", sign(t, p.key, "fetch-test-a", claims(nil), map[jose.HeaderKey]any{"jku": "https://example.com/keys"}), nil, http.StatusUnauthorized, "unauthenticated"},
		{"role only in a header", "GET", "/orders", "", valid, []string{"X-Gateway-Roles", "OPERATIONS"}, http.StatusForbidden, "forbidden"},
		{"undefined role", "GET", "/orders", "", sign(t, p.key, "fetch-test-a", claims(map[string]any{"roles": []string{"ADMIN"}}), nil), nil, http.StatusForbidden, "forbidden"},
		{"schema", "POST", "/orders", checkout, valid, nil, http.StatusBadRequest, "bad_request"},
		{"media type", "POST", "/orders", checkout, valid, []string{"Content-Type", "text/plain"}, http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{"body on a read", "GET", "/orders/wallet", "{}", valid, nil, http.StatusBadRequest, "bad_request"},
		{"no operation", "GET", "/orders/unknown", "", valid, nil, http.StatusNotFound, "not_found"},
	} {
		w := call(p.orders, c.method, c.path, c.body, c.token, c.headers...)
		var reply struct{ Error string }
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatalf("%s: refusal not decoded: %d", c.name, w.Code)
		}
		if w.Code != c.status || reply.Error != c.code {
			t.Errorf("%s: %d %q, want %d %q", c.name, w.Code, reply.Error, c.status, c.code)
		}
	}
	if got := len(p.orders.recent.receipts) - before; got != 0 {
		t.Fatalf("refused requests reached the handler: %d receipts", got)
	}
}

func TestProtectionAccountsBlockedRateAndLog(t *testing.T) {
	p := newProtectedStack(t)
	token := p.login(t, "customer1@fetch.test")
	// Accounts itself no longer believes an identity header.
	if w := call(p.accounts, "GET", "/accounts/me", "", "", "X-Gateway-Subject", "ops-01"); w.Code != http.StatusUnauthorized {
		t.Fatalf("forged identity reached Accounts: %d", w.Code)
	}
	if w := call(p.accounts, "GET", "/accounts/me", "", token, "X-Gateway-Subject", "ops-01"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"cust-001"`) {
		t.Fatalf("verified identity not used: %d %s; security log: %s", w.Code, w.Body, p.logged(t, p.accounts, w.Header().Get("X-Request-Id")))
	}

	w := call(p.orders, "GET", "/orders/wallet", "", token)
	log, err := os.ReadFile(filepath.Join(p.dir, guard.LogFile("orders")))
	if err != nil {
		t.Fatal(err)
	}
	admitted := `"kind":"request.admitted","request_id":"` + w.Header().Get("X-Request-Id") + `"`
	if w.Code != http.StatusOK || !strings.Contains(string(log), admitted) {
		t.Fatalf("admission not synced before the answer: %d; security log: %s", w.Code, p.logged(t, p.orders, w.Header().Get("X-Request-Id")))
	}

	control := p.orders.Control(p.secrets.control)
	setBlocked := func(list string) {
		r := httptest.NewRequest(http.MethodPut, "/blocked", strings.NewReader(list))
		r.Header.Set("Authorization", "Bearer "+string(p.secrets.control))
		rec := httptest.NewRecorder()
		control.ServeHTTP(rec, r)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("blocked list %s refused: %d", list, rec.Code)
		}
	}
	setBlocked(`["cust-001"]`)
	if w := call(p.orders, "GET", "/orders/wallet", "", token); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "account_blocked") {
		t.Fatalf("blocked account admitted: %d", w.Code)
	}
	setBlocked(`[]`)
	// A list above its size bound (10,000 IDs of 128 bytes) is refused by
	// size, not as malformed.
	large := httptest.NewRequest(http.MethodPut, "/blocked", strings.NewReader(`["`+strings.Repeat("x", 2<<20)+`"]`))
	large.Header.Set("Authorization", "Bearer "+string(p.secrets.control))
	rec := httptest.NewRecorder()
	control.ServeHTTP(rec, large)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "payload_too_large") {
		t.Fatalf("oversized blocked list: %d %s", rec.Code, rec.Body)
	}

	// orders.cancel allows 10 per minute per account; only admitted requests count.
	for i := range 11 {
		w := call(p.orders, "POST", "/orders/cancel/ORD-0000", "", token)
		want := http.StatusNotFound
		if i == 10 {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("cancel %d: status %d, want %d", i+1, w.Code, want)
		}
	}
}
