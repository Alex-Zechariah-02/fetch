// The blocked list's bounds: the contract's 10,000 accounts fit, one more
// does not.

package guard

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A list of maxBlocked IDs of the longest allowed length is taken as a
// whole; one more ID is refused and the list in force stays.
func TestBlockedListBounds(t *testing.T) {
	dir := t.TempDir()
	log, err := openLog(filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	defer log.close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	table, err := newTable([]Operation{{ID: "orders", API: "orders", Method: http.MethodGet, Target: "/orders", Roles: []string{"reader"}, Count: 2, Window: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	g := &Guard{api: "orders", log: log, table: table, roles: []string{"reader"}, limiter: newLimiter(), keys: map[string]*rsa.PublicKey{"k1": &key.PublicKey}, blockedPath: filepath.Join(dir, BlockedFile)}
	account := func(i int) string {
		id := fmt.Sprintf("acct-%d-", i)
		return id + strings.Repeat("x", MaxSubject-len(id))
	}
	put := func(count int) int {
		ids := make([]string, count)
		for i := range ids {
			ids[i] = account(i)
		}
		body, err := json.Marshal(ids)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		g.Blocked(w, httptest.NewRequest(http.MethodPut, "/blocked", bytes.NewReader(body)))
		return w.Code
	}
	if code := put(maxBlocked); code != http.StatusNoContent {
		t.Fatalf("%d blocked accounts: %d", maxBlocked, code)
	}
	if code := put(maxBlocked + 1); code == http.StatusNoContent {
		t.Fatalf("%d blocked accounts accepted", maxBlocked+1)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"k1","typ":"JWT"}`))
	token := func(subject string) string {
		payload, err := json.Marshal(map[string]any{"iss": Issuer, "aud": Audience, "sub": subject, "roles": []string{"reader"}, "exp": time.Now().Add(time.Minute).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		signing := header + "." + base64.RawURLEncoding.EncodeToString(payload)
		digest := sha256.Sum256([]byte(signing))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
	}
	handler := g.Wrap(http.HandlerFunc(ok))
	send := func(subject string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/orders", nil)
		r.Header.Set("Authorization", "Bearer "+token(subject))
		handler.ServeHTTP(w, r)
		return w.Code
	}
	if code := send(account(0)); code != http.StatusForbidden {
		t.Fatalf("a blocked account answered %d", code)
	}
	if code := send(account(maxBlocked)); code != http.StatusOK {
		t.Fatalf("a refused list replaced the one in force: %d", code)
	}
}
