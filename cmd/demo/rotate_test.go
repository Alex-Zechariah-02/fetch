// A rotation that never reached the gateway settings leaves no key pair: the
// next key command deletes the pair that the marker names, and keeps a pair
// that the settings name.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stoppedRotation writes what a rotation to kid leaves when it stops before
// the settings: the marker and the pair.
func stoppedRotation(t *testing.T, dir, kid string) []string {
	t.Helper()
	pair := []string{filepath.Join(dir, kid+"-key.pem"), filepath.Join(dir, kid+".pem")}
	operation := pending{Action: "rotate", Kid: kid, Private: pair[0], Config: strings.Repeat("0", 64)}
	if err := os.WriteFile(filepath.Join(dir, pendingFile), indented(operation), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range pair {
		if err := os.WriteFile(path, []byte("key"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return pair
}

func TestStoppedRotationLeavesNoPair(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	pair := stoppedRotation(t, dir, "stopped")
	if _, err := changeKeys(dir, newAdminClient(), "retire", "unknown"); !errors.Is(err, errUnknownKey) {
		t.Fatalf("the command after a stopped rotation: %v", err)
	}
	for _, path := range append(pair, filepath.Join(dir, pendingFile)) {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after a stopped rotation: %v", filepath.Base(path), err)
		}
	}
}

func TestStoppedRotationKeepsNamedPair(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	// "active" is in the settings, as after a change by hand and a rebind.
	pair := stoppedRotation(t, dir, "active")
	if _, err := changeKeys(dir, newAdminClient(), "retire", "unknown"); !errors.Is(err, errUnknownKey) {
		t.Fatalf("the command after a stopped rotation: %v", err)
	}
	for _, path := range pair {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("a key that the settings name: %v", err)
		}
	}
}
