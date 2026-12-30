// Gateway assertion key set hot-reload and refusal logging tests.

package services

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func makeEdAssertionKey(t *testing.T) (ed25519.PrivateKey, string, map[string]any) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	sum := sha256.Sum256(fmt.Appendf(nil, `{"crv":"Ed25519","kty":"OKP","x":"%s"}`, x))
	kid := base64.RawURLEncoding.EncodeToString(sum[:])
	jwk := map[string]any{
		"kty": "OKP", "crv": "Ed25519", "x": x, "kid": kid, "use": "sig", "alg": "EdDSA",
	}
	return priv, kid, jwk
}

func signTestAssertion(t *testing.T, priv ed25519.PrivateKey, kid, aud, method, path string, now time.Time) string {
	t.Helper()
	hdr, err := json.Marshal(map[string]string{"alg": "EdDSA", "kid": kid, "typ": "JWT"})
	if err != nil {
		t.Fatal(err)
	}
	pay, err := json.Marshal(map[string]any{
		"iss": assertionIssuer, "aud": aud, "sub": "alice", "roles": []string{"CUSTOMER"},
		"method": method, "path": path, "iat": now.Unix(), "exp": now.Add(30 * time.Second).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pay)
	sig := ed25519.Sign(priv, []byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// keepStamp gives path the modification time of before and checks that its size is the
// same too.
func keepStamp(t *testing.T, path string, before os.FileInfo) {
	t.Helper()
	if err := os.Chtimes(path, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("%s: %d bytes of %v, want %d of %v", path, after.Size(), after.ModTime(), before.Size(), before.ModTime())
	}
}

func TestAssertionKeysReload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "jwks.json")
		priv1, kid1, jwk1 := makeEdAssertionKey(t)
		priv2, kid2, jwk2 := makeEdAssertionKey(t)

		writeSet := func(keys ...map[string]any) {
			raw, err := json.Marshal(map[string]any{"keys": keys})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		writeSet(jwk1)

		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		a, err := loadAssertions(path, "orders", log)
		if err != nil {
			t.Fatal(err)
		}

		now := time.Now()
		req := func(priv ed25519.PrivateKey, kid string) *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/orders", nil)
			r.Header.Set(assertionHeader, signTestAssertion(t, priv, kid, "orders", http.MethodGet, "/orders", now))
			return r
		}

		if err := a.admit(req(priv1, kid1), now); err != nil {
			t.Fatalf("initial key1 rejected: %v", err)
		}
		if err := a.admit(req(priv2, kid2), now); err == nil {
			t.Fatal("key2 accepted before reload")
		}

		// A copy that keeps times gives another key set the size and time of the old one.
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		writeSet(jwk2)
		keepStamp(t, path, before)
		synctest.Sleep(1100 * time.Millisecond)

		if err := a.admit(req(priv2, kid2), time.Now()); err != nil {
			t.Fatalf("reloaded key2 rejected: %v", err)
		}
		if err := a.admit(req(priv1, kid1), time.Now()); err == nil {
			t.Fatal("removed key1 still accepted after reload")
		}

		if err := os.WriteFile(path, []byte("{bad"), 0o600); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(1100 * time.Millisecond)
		if err := a.admit(req(priv2, kid2), time.Now()); err != nil {
			t.Fatalf("key2 lost after bad reload: %v", err)
		}
	})
}

type lockLog struct {
	a      *assertions
	called bool
	held   bool
}

func (l *lockLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *lockLog) Handle(_ context.Context, _ slog.Record) error {
	l.called = true
	l.held = !l.a.mu.TryLock()
	if !l.held {
		l.a.mu.Unlock()
	}
	return nil
}

func (l *lockLog) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *lockLog) WithGroup(string) slog.Handler { return l }

func TestAssertionRefusalLoggedOutsideLock(t *testing.T) {
	handler := &lockLog{}
	a := &assertions{log: slog.New(handler)}
	handler.a = a
	r := httptest.NewRequest(http.MethodGet, "/orders", nil)
	if a.check(r, time.Now()) {
		t.Fatal("an unasserted request was admitted")
	}
	if !handler.called {
		t.Fatal("refusal not logged")
	}
	if handler.held {
		t.Fatal("refusal logged with the refusal lock held")
	}
}
