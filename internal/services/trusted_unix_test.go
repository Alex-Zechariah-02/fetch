// On Unix a service refuses a gateway key set another local account could
// rewrite, as the gateway refuses its own trust anchors.

//go:build unix

package services

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/trusted"
)

func TestGatewayKeySetMustBeTrusted(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(file, []byte(`{"keys":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o620, 0o602} {
		if err := os.Chmod(file, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := New(t.Context(), Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders, GatewayKey: file}); err == nil || !errors.Is(err, trusted.ErrWritable) {
			t.Errorf("key set with mode %o: %v", mode, err)
		}
	}
	// A private file passes the check and is then judged as a key set.
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(t.Context(), Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders, GatewayKey: file}); err == nil || !errors.Is(err, errKeySet) {
		t.Errorf("a trusted key set without keys: %v", err)
	}
}

func TestPrivateServiceKeyMustBeOwnerOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "orders.key")
	if err := os.WriteFile(keyPath, []byte(strings.Repeat("k", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604} {
		if err := os.Chmod(keyPath, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadKeys(dir, "inventory"); err == nil || !errors.Is(err, trusted.ErrNotPrivate) {
			t.Errorf("private key with mode %o: %v", mode, err)
		}
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKeys(dir, "inventory"); err != nil {
		t.Fatalf("owner-only private key refused: %v", err)
	}
}
