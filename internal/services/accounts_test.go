// Fetch Accounts: tokens and profiles, credential failures, and the methods
// and bodies each route accepts.

package services

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

func accountService(t *testing.T) (*Service, *rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	private := filepath.Join(dir, "private.pem")
	settings := filepath.Join(dir, "accounts.json")
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(private, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	document, err := json.Marshal(map[string]string{"kid": "fetch-test-a", "private_key_file": private})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(settings, document, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), Config{Name: "accounts", Keys: testKeys("accounts"), SigningSettingsFile: settings})
	if err != nil {
		t.Fatal(err)
	}
	return s, key, settings
}

func TestAccountsTokensAndProfiles(t *testing.T) {
	s, key, _ := accountService(t)
	for _, user := range Users() {
		body, err := json.Marshal(map[string]string{"email": user.Email, "password": "FetchDemo2026!"})
		if err != nil {
			t.Fatal(err)
		}
		w := serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: string(body)})
		if w.Code != http.StatusOK || w.Header().Get("X-Service") != "accounts" {
			t.Fatalf("login %s: status %d, service %q", user.ID, w.Code, w.Header().Get("X-Service"))
		}
		var reply struct {
			Token   string    `json:"token"`
			Expires time.Time `json:"expires_at"`
			User    User      `json:"user"`
		}
		if json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.User.ID != user.ID || reply.User.Home != user.Home {
			t.Fatalf("incorrect profile fields for %s", user.ID)
		}
		signed, err := jose.ParseSignedCompact(reply.Token, []jose.SignatureAlgorithm{jose.RS256})
		if err != nil {
			t.Fatal(err)
		}
		payload, err := signed.Verify(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		var claims struct {
			Issuer   string   `json:"iss"`
			Audience string   `json:"aud"`
			Subject  string   `json:"sub"`
			Roles    []string `json:"roles"`
			Issued   int64    `json:"iat"`
			Before   int64    `json:"nbf"`
			Expires  int64    `json:"exp"`
		}
		if json.Unmarshal(payload, &claims) != nil || claims.Issuer != "fetch-accounts" || claims.Audience != "fetch-gateway" || claims.Subject != user.ID || !slices.Equal(claims.Roles, user.Roles) || claims.Expires-claims.Issued != 900 || claims.Before != claims.Issued || reply.Expires.Unix() != claims.Expires || signed.Signatures[0].Header.KeyID != "fetch-test-a" {
			t.Fatalf("token profile for %s is invalid", user.ID)
		}
		for _, path := range []string{"/accounts/refresh", "/accounts/me"} {
			method := "GET"
			if strings.HasSuffix(path, "refresh") {
				method = "POST"
			}
			response := serviceRequest(s, fixture{method: method, path: path, subject: user.ID, roles: strings.Join(user.Roles, ",")})
			if response.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", user.ID, path, response.Code, response.Body)
			}
		}
	}
	state, err := json.Marshal(mustState(t, s))
	if err != nil {
		t.Fatal(err)
	}
	receipts, err := json.Marshal(s.recent.receipts)
	if err != nil {
		t.Fatal(err)
	}
	for i, secret := range []string{"FetchDemo2026!", "PRIVATE KEY", `"token":`, `"password":`} {
		if strings.Contains(string(state), secret) || strings.Contains(string(receipts), secret) {
			t.Fatalf("Accounts control data leaked secret %d", i)
		}
	}
}

func TestAccountsCredentialFailures(t *testing.T) {
	s, _, _ := accountService(t)
	unknown := serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: `{"email":"nobody@fetch.test","password":"wrong-password"}`})
	wrong := serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: `{"email":"customer1@fetch.test","password":"wrong-password"}`})
	if unknown.Code != http.StatusUnauthorized || wrong.Code != http.StatusUnauthorized || unknown.Body.String() != wrong.Body.String() || !strings.Contains(unknown.Body.String(), "invalid_credentials") {
		t.Fatalf("credential enumeration: %d %s / %d %s", unknown.Code, unknown.Body, wrong.Code, wrong.Body)
	}
	for _, path := range []string{"/accounts/refresh", "/accounts/me"} {
		method := "GET"
		if strings.HasSuffix(path, "refresh") {
			method = "POST"
		}
		if w := serviceRequest(s, fixture{method: method, path: path}); w.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s: %d", path, w.Code)
		}
	}
	if w := serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: strings.Repeat(" ", loginBody) + `{}`}); w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("login body limit: %d", w.Code)
	}
	// A body with both fields at their schema maxima in four-byte characters
	// is read, so it is answered as a failed sign-in, not as too large.
	widest := `{"email":"` + strings.Repeat("\U0001F600", 254) + `","password":"` + strings.Repeat("\U0001F600", 256) + `"}`
	if w := serviceRequest(s, fixture{method: "POST", path: "/accounts/login", body: widest}); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "invalid_credentials") {
		t.Errorf("a %d-byte login body within the schema: %d %s", len(widest), w.Code, w.Body)
	}
}

func TestAccountRouteMethodsAndBodies(t *testing.T) {
	s, _, _ := accountService(t)
	me := serviceRequest(s, fixture{method: "GET", path: "/accounts/me", subject: "cust-001", roles: "CUSTOMER"})
	if me.Code != http.StatusOK || !strings.Contains(me.Body.String(), `"user":`) || strings.Contains(me.Body.String(), `"token":`) {
		t.Fatalf("GET /accounts/me: %d, user %t, token %t", me.Code, strings.Contains(me.Body.String(), `"user":`), strings.Contains(me.Body.String(), `"token":`))
	}
	refresh := serviceRequest(s, fixture{method: "POST", path: "/accounts/refresh", subject: "cust-001", roles: "CUSTOMER"})
	if refresh.Code != http.StatusOK || !strings.Contains(refresh.Body.String(), `"token":`) {
		t.Fatalf("POST /accounts/refresh: %d, token %t", refresh.Code, strings.Contains(refresh.Body.String(), `"token":`))
	}
	for _, bad := range [][2]string{{"POST", "/accounts/me"}, {"GET", "/accounts/refresh"}, {"GET", "/accounts/login"}} {
		if w := serviceRequest(s, fixture{method: bad[0], path: bad[1], subject: "cust-001", roles: "CUSTOMER"}); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: status=%d, want 404", bad[0], bad[1], w.Code)
		}
	}
}
