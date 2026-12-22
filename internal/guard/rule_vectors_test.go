// The shared policytest rule cases answered by built-in protection: the token
// header and claims, the content codings and the rate decisions each get the
// gateway's answer. The keys file accepts the key IDs that the gateway loads.

package guard

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy/policytest"
)

// signRaw signs a hand-written header and payload with RS256.
func signRaw(t *testing.T, key *rsa.PrivateKey, header, payload string) string {
	t.Helper()
	input := base64.RawURLEncoding.EncodeToString([]byte(header)) + "." + base64.RawURLEncoding.EncodeToString([]byte(payload))
	digest := sha256.Sum256([]byte(input))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func TestHeaderVectors(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	keys := map[string]*rsa.PublicKey{"k1": &key.PublicKey}
	payload := policytest.Claims(Issuer, Audience, now)[0].Payload
	for _, tc := range policytest.Headers() {
		if _, reason := verify(keys, signRaw(t, key, tc.Members, payload), now); reason != tc.Reason {
			t.Errorf("%s: reason %q, want %q", tc.Name, reason, tc.Reason)
		}
	}
}

func TestClaimVectors(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	keys := map[string]*rsa.PublicKey{"k1": &key.PublicKey}
	for _, tc := range policytest.Claims(Issuer, Audience, now) {
		got, reason := verify(keys, signRaw(t, key, `{"alg":"RS256","kid":"k1"}`, tc.Payload), now)
		if reason != tc.Reason || got.subject != tc.Subject || !slices.Equal(got.roles, tc.Roles) {
			t.Errorf("%s: subject %q, roles %q, reason %q, want %q, %q, %q", tc.Name, got.subject, got.roles, reason, tc.Subject, tc.Roles, tc.Reason)
		}
	}
}

func TestCodingVectors(t *testing.T) {
	t.Parallel()
	schema := map[string]any{}
	compiled, err := compileSchema("codings", schema)
	if err != nil {
		t.Fatal(err)
	}
	rule := &rule{Operation: Operation{MaxBytes: MaxBody, Schema: schema}, schema: compiled}
	for _, tc := range policytest.Codings() {
		r := httptest.NewRequest(http.MethodPost, "/orders/note", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		for _, field := range tc.Fields {
			r.Header.Add("Content-Encoding", field)
		}
		refused := readBody(r, []byte("{}"), rule)
		if tc.Accepted && refused != nil || !tc.Accepted && (refused == nil || refused.reason != "content_encoding") {
			t.Errorf("%s: refusal %+v, want accepted %v", tc.Name, refused, tc.Accepted)
		}
	}
}

func TestRateVectors(t *testing.T) {
	t.Parallel()
	decisions := map[verdict]string{admitted: policytest.Admitted, exceeded: policytest.Exceeded, full: policytest.NoCapacity}
	for _, tc := range policytest.Rates() {
		l := newLimiter()
		admit := func(key string, at int64) (string, int64) {
			decision, wait := l.admit(counterKey{"read", key}, tc.Count, tc.Window, at)
			return decisions[decision], wait
		}
		for i := range tc.Fill {
			if decision, _ := admit(policytest.FillKey(i), policytest.RateStart); decision != policytest.Admitted {
				t.Fatalf("%s: fill key %d: %s", tc.Name, i, decision)
			}
		}
		for i, step := range tc.Steps {
			decision, wait := admit(step.Key, policytest.RateStart+step.At.Milliseconds())
			if decision != step.Decision || decision == policytest.Exceeded && wait != step.Wait {
				t.Errorf("%s: step %d: %s after %d s, want %s after %d s", tc.Name, i, decision, wait, step.Decision, step.Wait)
			}
		}
	}
}

func TestKeysFileRefusesUnusableIDs(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	public := filepath.Join(dir, "issuer.pem")
	if err := os.WriteFile(public, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	for id, accepted := range map[string]bool{
		"A": true, "a.b_c-d": true, strings.Repeat("a", 64): true,
		"": false, "bad kid": false, "-a": false, ".a": false, strings.Repeat("a", 65): false,
	} {
		listed, err := json.Marshal([]Key{{Kid: id, PublicKeyFile: public}})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, KeysFile)
		if err := os.WriteFile(path, listed, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = readKeys(path)
		if accepted && err != nil || !accepted && !errors.Is(err, keyIDError{entry: 1}) {
			t.Errorf("key ID %q: error %v, want accepted %v", id, err, accepted)
		}
	}
}
