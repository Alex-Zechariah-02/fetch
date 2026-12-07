// A path the demo cannot check (here one through a regular file, which Linux
// answers with ENOTDIR) is reported as its real error, never as an existing
// file.

//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStatErrorsAreNotReportedAsExisting(t *testing.T) {
	plain := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	through := filepath.Join(plain, "policy.json")
	err := migrate([]string{"-out", through})
	if err == nil || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("migrate -out through a file: %v, want the stat error", err)
	}
	if _, err := readIdentity(plain); err == nil || !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("readIdentity of a file: %v, want the stat error", err)
	}
}
