// A rotation whose settings cannot be replaced takes its key pair back.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestFailedRotationLeavesNoPair(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	// Windows refuses to rename over a file that is open.
	settings, err := os.Open(filepath.Join(dir, configFile))
	if err != nil {
		t.Fatal(err)
	}
	_, err = changeKeys(dir, newAdminClient(), "rotate", "")
	if closed := settings.Close(); closed != nil {
		t.Fatal(closed)
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("rotation with the settings held open: %v", err)
	}
	left, err := filepath.Glob(filepath.Join(dir, "fetch-*.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("a failed rotation left %q", left)
	}
	if _, err := os.Stat(filepath.Join(dir, pendingFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the marker of a failed rotation: %v", err)
	}
}
