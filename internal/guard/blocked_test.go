// The blocked list's bounds: the contract's 10,000 accounts fit, one more
// does not.

package guard

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

// A list of maxBlocked IDs of the longest allowed length is taken as a
// whole; one more ID is refused and the list in force stays.
func TestBlockedListBounds(t *testing.T) {
	dir := t.TempDir()
	log, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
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
	g := &Guard{api: "orders", log: log, table: table, roles: []string{"reader"}, limiter: newLimiter(), keys: map[string]*rsa.PublicKey{"k1": &key.PublicKey}, blockedFile: settingsFile{path: filepath.Join(dir, BlockedFile)}}
	account := func(i int) string {
		id := fmt.Sprintf("acct-%d-", i)
		return id + strings.Repeat("x", policy.MaxSubjectLength-len(id))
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

// A temporary that a crash left beside the blocked list is gone after the next
// replacement, so crashes cannot pile files up in the list's folder.
func TestReplaceFileRemovesACrashedTemporary(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "blocked.json")
	stale := filepath.Join(filepath.Dir(path), ".blocked.json.new")
	if err := os.WriteFile(stale, []byte("[\"half"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&settingsFile{path: path}).replace(t.Context(), []byte("[]"), func() {}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "blocked.json" {
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("the list's folder holds %v, want only blocked.json", names)
	}
}

// Replacements that arrive together run one at a time: the file holds one
// complete list, the one in force.
func TestReplacementsRunOneAtATime(t *testing.T) {
	t.Parallel()
	f := &settingsFile{path: filepath.Join(t.TempDir(), BlockedFile)}
	var inForce []byte
	var group sync.WaitGroup
	for i := range 16 {
		data := []byte("[" + strings.Repeat(`"cust-001",`, i) + `"cust-002"]`)
		group.Go(func() {
			if err := f.replace(t.Context(), data, func() { inForce = data }, func(context.Context) error { return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	stored, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, inForce) {
		t.Fatalf("the file holds %s, in force is %s", stored, inForce)
	}
}
