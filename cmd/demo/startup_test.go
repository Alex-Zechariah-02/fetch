// Test that demo up refuses a state folder left by an earlier setup before
// it builds anything, and moves or deletes nothing in it.

package main

import (
	"bufio"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestUpRefusesEarlierSetupBeforeBuilding(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"version":1,"gateway":{"database":` + string(marshal(filepath.Join(state, databaseFile))) + `}}`
	files := map[string]string{configFile: config, "fixture.secret": "earlier secret", databaseFile + ".lock": ""}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(state, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The unused bootstrap database the earlier setup left: the case the removed
	// recognition used to move aside and replace.
	db, err := sql.Open("sqlite", filepath.Join(state, databaseFile))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE deployment (id INTEGER, mode TEXT);
		INSERT INTO deployment VALUES (1, 'bootstrap_locked');
		CREATE TABLE base (id INTEGER, confirmed INTEGER, provisional INTEGER, deadline INTEGER);
		INSERT INTO base VALUES (1, NULL, NULL, NULL);
		CREATE TABLE administrator (name TEXT);
		CREATE TABLE revision (id INTEGER);
		CREATE TABLE candidate (id INTEGER);
		CREATE TABLE activation (id INTEGER);
		CREATE TABLE override (id INTEGER);
	`)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatalf("earlier database: %v %v", err, closeErr)
	}
	database := digestOf(t, filepath.Join(state, databaseFile))
	identity := map[string]string{"format": "gateway-demo-1", "directory": state, "config_sha256": digestOf(t, filepath.Join(state, configFile)), "fixture_secret_sha256": digestOf(t, filepath.Join(state, "fixture.secret"))}
	files[identityFile] = string(indented(identity))
	if err := os.WriteFile(filepath.Join(state, identityFile), []byte(files[identityFile]), 0o600); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	fetch := filepath.Join(workspace, "fetch")
	for _, dir := range []string{filepath.Join(workspace, "apiward", "cmd", "apiward"), filepath.Join(fetch, "cmd", "demo")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fetch, "go.mod"), []byte("module startup-test\n\ngo 1.26.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(fetch)
	host := localHost(home, false)
	// No server starts: an OS-allocated probe port lets the package run beside real-stack tests.
	host.addresses = []string{"127.0.0.1:0"}
	host.input = bufio.NewReader(strings.NewReader(""))
	host.build = func(sources) (builtPrograms, error) {
		t.Error("built before refusing the earlier setup")
		return builtPrograms{}, errors.New("not built")
	}
	err = host.up("", false, false)
	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("up did not refuse the earlier setup: %v", err)
	}
	if !strings.Contains(err.Error(), "-fresh") {
		t.Errorf("refusal does not name -fresh: %v", err)
	}
	entries, err := os.ReadDir(home)
	if err != nil || len(entries) != 1 {
		t.Fatalf("refusal created or moved folders: %v %v", entries, err)
	}
	if after, err := demoDigest(filepath.Join(state, databaseFile)); err != nil || after != database {
		t.Errorf("refusal changed the earlier database: %v", err)
	}
	for name, data := range files {
		got, err := os.ReadFile(filepath.Join(state, name))
		if err != nil || string(got) != data {
			t.Errorf("refusal changed %s: %v", name, err)
		}
	}
}
