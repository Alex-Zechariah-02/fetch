// Retirement reports an incomplete cleanup after the gateway reload.

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRetireReportsFailedFileRemoval(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	public := filepath.Join(dir, "old.pem")
	if err := os.Mkdir(public, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "occupied"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{"gateway": map[string]any{"jwt": map[string]any{"keys": []trustedKey{
		{Kid: "active", PublicKeyFile: "active.pem"},
		{Kid: "old", PublicKeyFile: public},
	}}}}
	if err := os.WriteFile(filepath.Join(dir, configFile), indented(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := identifyDemo(dir); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/admin/keys/reload" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	admin := newAdminClientAt(strings.TrimPrefix(server.URL, "http://"))
	if _, err := changeKeys(dir, admin, "retire", "old"); err == nil || !strings.Contains(err.Error(), "could not delete") {
		t.Fatalf("retirement reported complete after the retired file could not be removed: %v", err)
	}
}
