// The standalone mode's routing and identity: API paths go to their service,
// and only the token's claims, never the client's headers, name the caller.

package main

import (
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestStandaloneRoutes(t *testing.T) {
	for path, want := range map[string]string{
		"/orders": "orders", "/orders/mine": "orders", "/inventory/merchants": "inventory", "/accounts/login": "accounts",
		"/reports/summary": "reports", "/support/tickets": "support", "/support": "", "/": "", "/store/MER-001": "", "/assets/app.js": "",
	} {
		if got := apiOf(path); got != want {
			t.Errorf("%s goes to %q, want %q", path, got, want)
		}
	}
}

func TestPagesAndServicesShareNoPath(t *testing.T) {
	t.Parallel()
	for _, page := range sitePages {
		if got := apiOf(page); got != "" {
			t.Errorf("page %s goes to %q, want the shop", page, got)
		}
	}
	for _, route := range sitePrefixes {
		path := route.prefix + "x"
		if got := apiOf(path); got != "" {
			t.Errorf("page %s goes to %q, want the shop", path, got)
		}
	}
	for _, operation := range services.Operations() {
		path := strings.ReplaceAll(operation.Target, "*", "x")
		if got := apiOf(path); got != operation.API {
			t.Errorf("operation %s at %s goes to %q, want %q", operation.ID, path, got, operation.API)
		}
	}
}

func TestStandaloneIdentity(t *testing.T) {
	forged := httptest.NewRequest(http.MethodGet, "/orders/mine", nil)
	forged.Header.Set("X-Gateway-Subject", "ops-001")
	forged.Header.Set("X-Gateway-Roles", "OPERATIONS")
	copyIdentity(forged)
	if forged.Header.Get("X-Gateway-Subject") != "" || forged.Header.Get("X-Gateway-Roles") != "" {
		t.Fatal("identity headers sent by the client reached the service")
	}

	// Any key will do: the standalone mode never verifies the signature.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := jwt.Signed(signer).Claims(map[string]any{"sub": "cust-001", "roles": []string{"CUSTOMER"}}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	signed := httptest.NewRequest(http.MethodGet, "/orders/mine", nil)
	signed.Header.Set("Authorization", "Bearer "+token)
	signed.Header.Set("X-Gateway-Subject", "ops-001")
	copyIdentity(signed)
	if signed.Header.Get("X-Gateway-Subject") != "cust-001" || signed.Header.Get("X-Gateway-Roles") != "CUSTOMER" {
		t.Fatalf("token claims not copied: subject %q, roles %q", signed.Header.Get("X-Gateway-Subject"), signed.Header.Get("X-Gateway-Roles"))
	}
}

func TestPrepareFolderKeepsThePreviousRunWhenAWriteFails(t *testing.T) {
	// Serial: a process that a parallel test forks holds a closed lock until its exec.
	dir := filepath.Join(t.TempDir(), "run")
	if err := prepareOnce(dir, map[string][]byte{secretFile: []byte("old secret"), signingFile: []byte("old signing")}); err != nil {
		t.Fatal(err)
	}
	// "a" as a file and "a" as the folder of "a/b" cannot both be written.
	err := prepareOnce(dir, map[string][]byte{"a": []byte("file"), "a/b": []byte("nested")})
	if err == nil {
		t.Fatal("a write that cannot succeed replaced the folder")
	}
	secret, err := os.ReadFile(filepath.Join(dir, secretFile))
	if err != nil || string(secret) != "old secret" {
		t.Fatalf("the previous run's %s does not hold the old secret (error %v)", secretFile, err)
	}
	entries, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	lock := "." + filepath.Base(dir) + ".lock"
	for _, entry := range entries {
		if entry.Name() != filepath.Base(dir) && entry.Name() != lock {
			t.Errorf("the parent folder holds %s, want only %s and %s", entry.Name(), filepath.Base(dir), lock)
		}
	}
}

func TestPrepareFolderRestoresAFolderLeftAside(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	dir := filepath.Join(parent, "run")
	aside := filepath.Join(parent, "."+filepath.Base(dir)+".old")
	if err := os.Mkdir(aside, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{secretFile: []byte("old secret"), signingFile: []byte("old signing")} {
		if err := os.WriteFile(filepath.Join(aside, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// "a" as a file and "a" as the folder of "a/b" cannot both be written.
	err := prepareOnce(dir, map[string][]byte{"a": []byte("file"), "a/b": []byte("nested")})
	if err == nil {
		t.Fatal("a write that cannot succeed replaced the folder")
	}
	secret, err := os.ReadFile(filepath.Join(dir, secretFile))
	if err != nil || string(secret) != "old secret" {
		t.Fatalf("the restored %s does not hold the old secret (error %v)", secretFile, err)
	}
}

func TestPrepareFolderRefusesASecondRunWhileTheFirstRuns(t *testing.T) {
	// Serial: a process that a parallel test forks holds a closed lock until its exec.
	dir := filepath.Join(t.TempDir(), "run")
	first, err := prepareFolder(dir, map[string][]byte{secretFile: []byte("first secret"), signingFile: []byte("first signing")})
	if err != nil {
		t.Fatal(err)
	}
	next := map[string][]byte{secretFile: []byte("second secret"), signingFile: []byte("second signing")}
	second, err := prepareFolder(dir, next)
	if err == nil {
		t.Fatalf("a second run replaced the folder of a run still in progress (closing its lock: %v)", second.Close())
	}
	secret, err := os.ReadFile(filepath.Join(dir, secretFile))
	if err != nil || string(secret) != "first secret" {
		t.Fatalf("the running run's %s does not hold its secret (error %v)", secretFile, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := prepareOnce(dir, next); err != nil {
		t.Fatalf("a run after the first one ended was refused: %v", err)
	}
	secret, err = os.ReadFile(filepath.Join(dir, secretFile))
	if err != nil || string(secret) != "second secret" {
		t.Fatalf("the next run's %s does not hold its secret (error %v)", secretFile, err)
	}
}

// prepareOnce prepares dir for a run that ends at once, releasing its lock.
func prepareOnce(dir string, files map[string][]byte) error {
	lock, err := prepareFolder(dir, files)
	if err != nil {
		return err
	}
	return lock.Close()
}
