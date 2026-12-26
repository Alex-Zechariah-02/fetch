// Recovery tests for interrupted key rotation: the pending operation marker,
// its completion before another command, and a changed-settings refusal.

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func signingKid(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, signingFile))
	if err != nil {
		t.Fatal(err)
	}
	var signing struct {
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(data, &signing); err != nil {
		t.Fatal(err)
	}
	return signing.Kid
}

func trustedKids(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, configFile))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Gateway struct {
			JWT struct {
				Keys []trustedKey `json:"keys"`
			} `json:"jwt"`
		} `json:"gateway"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	kids := make([]string, 0, len(config.Gateway.JWT.Keys))
	for _, key := range config.Gateway.JWT.Keys {
		kids = append(kids, key.Kid)
	}
	return kids
}

func TestFailedReloadLeavesPendingRotate(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/admin/keys/reload" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	admin := adminAt(strings.TrimPrefix(server.URL, "http://"))
	if _, err := changeKeys(dir, admin, "rotate", ""); err == nil || !errors.Is(err, errReloadUnconfirmed) {
		t.Fatalf("failed reload: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keys.pending")); err != nil {
		t.Fatalf("pending operation: %v", err)
	}
	var operation pending
	if err := decodeRecord(filepath.Join(dir, pendingFile), &operation); err != nil {
		t.Fatal(err)
	}
	private, public := pairFiles(dir, operation.Kid)
	for path, recorded := range map[string]string{private: operation.PrivateDigest, public: operation.PublicDigest} {
		if digest, err := demoDigest(path); err != nil || digest != recorded {
			t.Errorf("the marker records %q for %s, which has %q (%v)", recorded, path, digest, err)
		}
	}
	if kid := signingKid(t, dir); kid != "active" {
		t.Fatalf("signing key %q, want active", kid)
	}
}

func TestPendingRotateFinishesBeforeNewCommand(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	var status atomic.Int32
	status.Store(http.StatusInternalServerError)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/admin/keys/reload" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(int(status.Load()))
	}))
	t.Cleanup(server.Close)
	admin := adminAt(strings.TrimPrefix(server.URL, "http://"))
	if _, err := changeKeys(dir, admin, "rotate", ""); err == nil {
		t.Fatal("the interrupted rotation reported success")
	}
	kids := trustedKids(t, dir)
	if len(kids) != 2 {
		t.Fatalf("trusted keys after the interrupted rotation: %v", kids)
	}
	rotated := kids[1]
	status.Store(http.StatusOK)
	_, err := changeKeys(dir, admin, "retire", "x")
	if err == nil || !errors.Is(err, errRecovery) {
		t.Fatalf("recovery error: %v", err)
	}
	if kid := signingKid(t, dir); kid != rotated {
		t.Fatalf("signing key %q, want the interrupted rotation's %q", kid, rotated)
	}
	if _, err := os.Stat(filepath.Join(dir, "keys.pending")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending operation after recovery: %v", err)
	}
	if kids := trustedKids(t, dir); len(kids) != 2 || kids[0] != "active" || kids[1] != rotated {
		t.Fatalf("trusted keys after recovery: %v", kids)
	}
}

func TestPendingConfigMismatchRefusesRecovery(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	private, _ := pairFiles(dir, stoppedKid)
	record := indented(pending{Action: "rotate", Kid: stoppedKid, Private: private, Config: strings.Repeat("0", 64)})
	path := filepath.Join(dir, "keys.pending")
	if err := os.WriteFile(path, record, 0o600); err != nil {
		t.Fatal(err)
	}
	// gateway.json now matches neither the bound identity nor the pending record.
	if err := os.WriteFile(filepath.Join(dir, configFile), []byte(`{"gateway":{"jwt":{"keys":[]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, signingFile))
	if err != nil {
		t.Fatal(err)
	}
	var reloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reloads.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	admin := adminAt(strings.TrimPrefix(server.URL, "http://"))
	_, err = changeKeys(dir, admin, "retire", "x")
	var mismatch *pendingMismatch
	if err == nil || !errors.As(err, &mismatch) || mismatch.dir != dir {
		t.Fatalf("changed settings error: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(dir, signingFile))
	if err != nil || string(after) != string(before) {
		t.Fatalf("signing settings changed: %v", err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != string(record) {
		t.Fatalf("pending operation changed: %v", err)
	}
	if reloads.Load() != 0 {
		t.Fatalf("changed settings were reloaded %d times", reloads.Load())
	}
}

func TestPendingWithoutSettingsChangeIsRemoved(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	digest, err := demoDigest(filepath.Join(dir, configFile))
	if err != nil {
		t.Fatal(err)
	}
	identity, err := readIdentity(dir)
	if err != nil || identity.Config != digest {
		t.Fatalf("bound identity digest %q: %v", identity.Config, err)
	}
	private, _ := pairFiles(dir, stoppedKid)
	record := indented(pending{Action: "rotate", Kid: stoppedKid, Private: private, Config: digest})
	path := filepath.Join(dir, "keys.pending")
	if err := os.WriteFile(path, record, 0o600); err != nil {
		t.Fatal(err)
	}
	var reloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reloads.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	admin := adminAt(strings.TrimPrefix(server.URL, "http://"))
	_, err = changeKeys(dir, admin, "retire", "unknown")
	if err == nil || !errors.Is(err, errUnknownKey) {
		t.Fatalf("requested retirement: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending operation without a settings change: %v", err)
	}
	if reloads.Load() != 0 {
		t.Fatalf("a discarded operation was reloaded %d times", reloads.Load())
	}
}

func TestPendingRotateRefusesChangedSecret(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	var status atomic.Int32
	status.Store(http.StatusInternalServerError)
	var reloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/admin/keys/reload" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		reloads.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	t.Cleanup(server.Close)
	admin := adminAt(strings.TrimPrefix(server.URL, "http://"))
	if _, err := changeKeys(dir, admin, "rotate", ""); err == nil {
		t.Fatal("the interrupted rotation reported success")
	}
	path := filepath.Join(dir, "keys.pending")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pending operation: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, secretFile), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	status.Store(http.StatusOK)
	before := reloads.Load()
	_, err := changeKeys(dir, admin, "retire", "x")
	if err == nil || !errors.Is(err, errSecretChanged) {
		t.Fatalf("changed secret error: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pending operation after a changed secret: %v", err)
	}
	if reloads.Load() != before {
		t.Fatalf("changed secret was reloaded %d times", reloads.Load()-before)
	}
}
