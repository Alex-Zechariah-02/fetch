// The shared request vectors of package policytest answered by built-in
// protection: path canonicality, body media and document checks, token
// validity times and the body ceiling each get the gateway's answer.

package guard

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy/policytest"
	"github.com/go-jose/go-jose/v4"
)

func TestTargetVectors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	defer log.close()
	table, err := newTable([]Operation{
		{ID: "all", API: "orders", Method: http.MethodGet, Target: "/*", Count: 100, Window: time.Minute},
	})
	if err != nil {
		t.Fatal(err)
	}
	g := &Guard{api: "orders", log: log, table: table, limiter: newLimiter(), blockedPath: filepath.Join(dir, BlockedFile)}
	empty := map[string]bool{}
	g.blocked.Store(&empty)
	handler := g.Wrap(http.HandlerFunc(ok))
	for _, tc := range policytest.Targets() {
		r := httptest.NewRequest(http.MethodGet, tc.Target, nil)
		r.RemoteAddr = "192.0.2.1:1234"
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		switch {
		case tc.Canonical && w.Code == http.StatusBadRequest:
			t.Errorf("%s: status=400, want other than 400", tc.Target)
		case !tc.Canonical && w.Code != http.StatusBadRequest:
			t.Errorf("%s: status=%d, want 400", tc.Target, w.Code)
		}
	}
}

func TestBodyVectors(t *testing.T) {
	t.Parallel()
	schema := map[string]any{}
	compiled, err := compileSchema("bodies", schema)
	if err != nil {
		t.Fatal(err)
	}
	rule := &rule{Operation: Operation{MaxBytes: MaxBody, Schema: schema}, schema: compiled}
	for _, tc := range policytest.Bodies() {
		r := httptest.NewRequest(http.MethodPost, "/orders/note", strings.NewReader(tc.Data))
		for _, field := range tc.Media {
			r.Header.Add("Content-Type", field)
		}
		refused := readBody(r, []byte(tc.Data), rule)
		switch {
		case !tc.MediaOK:
			if refused == nil || refused.reason != "media_type" {
				t.Errorf("%s: refusal %+v, want reason media_type", tc.Name, refused)
			}
		case tc.Reason == "":
			if refused != nil {
				t.Errorf("%s: reason %q, want accepted", tc.Name, refused.reason)
			}
		default:
			if refused == nil || refused.reason != tc.Reason {
				t.Errorf("%s: refusal %+v, want reason %q", tc.Name, refused, tc.Reason)
			}
		}
	}
}

func TestTokenVectors(t *testing.T) {
	t.Parallel()
	trusted, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sign := func(key *rsa.PrivateKey, claims map[string]any) string {
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", "k1"))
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
	keys := map[string]*rsa.PublicKey{"k1": &trusted.PublicKey}
	for _, tc := range policytest.Tokens() {
		claims := map[string]any{"iss": Issuer, "aud": Audience, "sub": "cust-001", "exp": now.Add(tc.Exp).Unix()}
		if tc.HasNotBefore {
			claims["nbf"] = now.Add(tc.NotBefore).Unix()
		}
		if _, reason := verify(keys, sign(trusted, claims), now); reason != tc.Reason {
			t.Errorf("%s: reason %q, want %q", tc.Name, reason, tc.Reason)
		}
	}
}

func TestCeilingVectors(t *testing.T) {
	t.Parallel()
	schema := map[string]any{}
	compiled, err := compileSchema("ceilings", schema)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range policytest.Ceilings() {
		rule := &rule{Operation: Operation{MaxBytes: int(tc.Limit), Schema: schema}, schema: compiled}
		data := []byte(`{"a":"` + strings.Repeat("x", int(tc.Length)-8) + `"}`)
		r := httptest.NewRequest(http.MethodPost, "/orders/note", bytes.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		r.ContentLength = tc.Length
		body, refused := bufferBody(r)
		if refused == nil {
			refused = readBody(r, body, rule)
		}
		if tc.Fits {
			if refused != nil {
				t.Errorf("%s: reason %q, want admitted", tc.Name, refused.reason)
			}
		} else if refused == nil || refused.reason != "too_large" {
			t.Errorf("%s: refusal %+v, want reason too_large", tc.Name, refused)
		}
	}
}
