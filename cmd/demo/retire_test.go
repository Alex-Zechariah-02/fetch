// Retirement deletes the pair that it recorded once the gateway's reload is
// confirmed, keeps every other file, and reports an incomplete cleanup.

package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// trustOld makes dir's settings trust the key stoppedKid beside the active one.
func trustOld(t *testing.T, dir string) (private, public string) {
	t.Helper()
	private, public = pairFiles(dir, stoppedKid)
	config := map[string]any{"gateway": map[string]any{"jwt": map[string]any{"keys": []trustedKey{
		{Kid: "active", PublicKeyFile: "active.pem"},
		{Kid: stoppedKid, PublicKeyFile: public},
	}}}}
	if err := errors.Join(os.WriteFile(filepath.Join(dir, configFile), indented(config), 0o600), identifyDemo(dir)); err != nil {
		t.Fatal(err)
	}
	return private, public
}

// reloads serves the key reload and answers it with status.
func reloads(t *testing.T, status *atomic.Int32) *adminClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/admin/keys/reload" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(int(status.Load()))
	}))
	t.Cleanup(server.Close)
	return adminAt(strings.TrimPrefix(server.URL, "http://"))
}

// writeKeys writes a real pair for the key stoppedKid into dir.
func writeKeys(t *testing.T, dir string) {
	t.Helper()
	private, public, err := signingKeys()
	if err == nil {
		err = writePair(dir, stoppedKid, private, public)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// A file that took the name of one half before the retirement stays, and so does the
// other half: nothing proves any more that the two belong together.
func TestRetireKeepsAnUnprovenPair(t *testing.T) {
	t.Parallel()
	other, _, err := signingKeys()
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		text   string
		public bool // the public half is the foreign file
	}{"no key": {text: "foreign"}, "another key": {text: string(other)}, "no public key": {"foreign", true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := operatorTestState(t)
			foreign, half := trustOld(t, dir)
			if tc.public {
				foreign, half = half, foreign
			}
			writeKeys(t, dir)
			if err := os.WriteFile(foreign, []byte(tc.text), 0o600); err != nil {
				t.Fatal(err)
			}
			var status atomic.Int32
			status.Store(http.StatusOK)
			if _, err := changeKeys(dir, reloads(t, &status), "retire", stoppedKid); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(foreign); err != nil || string(data) != tc.text {
				t.Errorf("the other file: %v, want it unchanged", err)
			}
			if _, err := os.Stat(half); err != nil {
				t.Errorf("the half that nothing proves: %v, want it kept", err)
			}
		})
	}
}

func TestRetireReportsFailedFileRemoval(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	_, public := trustOld(t, dir)
	if err := os.Mkdir(public, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "occupied"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var status atomic.Int32
	status.Store(http.StatusOK)
	if _, err := changeKeys(dir, reloads(t, &status), "retire", stoppedKid); err == nil || !errors.Is(err, errLeftover) {
		t.Fatalf("retirement reported complete after the retired file could not be removed: %v", err)
	}
}

func TestRetireDeletesTheRecordedPair(t *testing.T) {
	t.Parallel()
	for _, changed := range []bool{false, true} {
		dir := operatorTestState(t)
		private, public := trustOld(t, dir)
		writeKeys(t, dir)
		var status atomic.Int32
		status.Store(http.StatusInternalServerError)
		admin := reloads(t, &status)
		if _, err := changeKeys(dir, admin, "retire", stoppedKid); !errors.Is(err, errReloadUnconfirmed) {
			t.Fatalf("a retirement without a reload: %v", err)
		}
		if changed {
			if err := os.WriteFile(private, []byte("foreign"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		status.Store(http.StatusOK)
		if _, err := changeKeys(dir, admin, "retire", stoppedKid); !errors.Is(err, errRecovery) {
			t.Fatalf("the command after the interruption: %v", err)
		}
		if _, err := os.Stat(public); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the public file of the retired key: %v", err)
		}
		data, err := os.ReadFile(private)
		if changed && string(data) != "foreign" {
			t.Errorf("a file that changed after the interruption holds %q (%v)", data, err)
		}
		if !changed && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the private file of the retired key: %v", err)
		}
	}
}
