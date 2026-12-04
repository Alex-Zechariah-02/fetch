// A website build installs again when node_modules holds no finished install.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildReinstallsAnUnfinishedInstall(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	if err := os.Mkdir(filepath.Join(folder, "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := buildWebsite(folder, filepath.Join(t.TempDir(), "site"))
	if err == nil || !strings.Contains(err.Error(), "npm ci") {
		t.Fatalf("a node_modules folder without a finished install: %v", err)
	}
}
