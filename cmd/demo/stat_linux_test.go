// A path the demo cannot check (here one through a regular file, which Linux
// answers with ENOTDIR) is reported as its real error, never as an existing
// file.

//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatErrorsAreNotReportedAsExisting(t *testing.T) {
	plain := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	through := filepath.Join(plain, "policy.json")
	err := migrate([]string{"-out", through})
	if err == nil || strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("migrate -out through a file: %v, want the stat error", err)
	}
	if _, err := readIdentity(plain); err == nil || strings.Contains(err.Error(), "unsupported") || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("readIdentity of a file: %v, want the stat error", err)
	}
}
