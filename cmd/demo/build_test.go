// A website build installs again unless node_modules holds a finished install
// of the packages that the lockfile names.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildReinstallsAnUnfinishedInstall(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	if err := os.Mkdir(filepath.Join(folder, "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := buildWebsite(folder, filepath.Join(t.TempDir(), "site"))
	var npmErr *npmError
	if err == nil || !errors.As(err, &npmErr) || len(npmErr.args) == 0 || npmErr.args[0] != "ci" {
		t.Fatalf("a node_modules folder without a finished install: %v", err)
	}
}

// The packages decide, not the file times: here every record of an install is
// newer than the lockfile.
func TestInstalledComparesThePackages(t *testing.T) {
	t.Parallel()
	const (
		react   = `"node_modules/react":{"version":"19.3.1","integrity":"sha512-a"}`
		older   = `"node_modules/react":{"version":"19.3.0","integrity":"sha512-b"}`
		altered = `"node_modules/react":{"version":"19.3.1","integrity":"sha512-b"}`
		vite    = `"node_modules/vite":{"version":"8.4.5","integrity":"sha512-c"}`
		native  = `"node_modules/native":{"version":"1.0.0","integrity":"sha512-d","optional":true}`
		project = `"":{"name":"shop"}`
	)
	for name, tc := range map[string]struct {
		lock, record string
		want         bool
	}{
		"the same packages":                {project + "," + react + "," + vite, react + "," + vite, true},
		"an absent package of a platform":  {react + "," + native, react, true},
		"another version":                  {react, older, false},
		"the same version, other contents": {react, altered, false},
		"an absent package":                {react + "," + vite, react, false},
		"a package the lockfile dropped":   {react, react + "," + vite, false},
	} {
		folder := t.TempDir()
		if err := os.Mkdir(filepath.Join(folder, "node_modules"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, file := range []struct{ path, packages string }{{"package-lock.json", tc.lock}, {filepath.Join("node_modules", ".package-lock.json"), tc.record}} {
			if err := os.WriteFile(filepath.Join(folder, file.path), []byte(`{"packages":{`+file.packages+"}}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := installed(folder); got != tc.want {
			t.Errorf("%s: installed %t, want %t", name, got, tc.want)
		}
	}
}
