// A folder that demo replaces whole is replaced only when it holds nothing
// but what demo writes there; anything else stays as it is.

package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// websiteBuild makes a source folder with a finished install and a build of
// one page, and puts an npm that does nothing first in the path.
func websiteBuild(t *testing.T) string {
	t.Helper()
	bin, source := t.TempDir(), t.TempDir()
	name, script := "npm", "#!/bin/sh\nexit 0\n"
	if runtime.GOOS == "windows" {
		name, script = "npm.cmd", "@echo off\r\nexit /b 0\r\n"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	plant(t, source, "package-lock.json", filepath.Join("node_modules", ".package-lock.json"), filepath.Join("dist", "index.html"))
	return source
}

// refusesForeign fails t unless write, which replaces target, refuses a
// foreign file in each of folders, names it and changes nothing.
func refusesForeign(t *testing.T, target string, folders []string, write func() error) {
	t.Helper()
	for _, dir := range folders {
		file := filepath.Join(dir, "notes.txt")
		plant(t, dir, "notes.txt")
		before := contents(t, filepath.Dir(target))
		err := write()
		var named *foreignFile
		if !errors.Is(err, errForeignFolder) || !errors.As(err, &named) || named.path != file {
			t.Errorf("%s: %v, want a refusal that names it", file, err)
		}
		if after := contents(t, filepath.Dir(target)); !maps.Equal(before, after) {
			t.Errorf("%s: the refusal changed %v to %v", file, before, after)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBuildWebsiteRefusesAForeignFolder(t *testing.T) {
	// Serial: websiteBuild sets PATH.
	source := websiteBuild(t)
	target := filepath.Join(t.TempDir(), "site")
	refusesForeign(t, target, []string{target, asideFolder(target), stagedFolder(target)}, func() error { return buildWebsite(source, target) })
	// An earlier build, and what a stopped build left beside it, are replaced.
	plant(t, target, "index.html", filepath.Join("assets", "index-Cyac2MAt.js.gz"))
	plant(t, asideFolder(target), filepath.Join("assets", "ITM-001-CSLy4NzP.webp"))
	if err := os.Mkdir(stagedFolder(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := buildWebsite(source, target); err != nil {
		t.Fatalf("replacing an earlier build: %v", err)
	}
	// The parent, the website and its page.
	left := slices.Collect(maps.Keys(contents(t, filepath.Dir(target))))
	if len(left) != 3 || !slices.Contains(left, filepath.Join(target, "index.html")) {
		t.Fatalf("after the build the folder holds %v, want only the new page", left)
	}
}

// One foreign website stops both builds, so the other one keeps its files.
func TestBuildWebsitesChecksBothFirst(t *testing.T) {
	// Serial: websiteBuild sets PATH.
	source := websiteBuild(t)
	root, web := t.TempDir(), filepath.Join(t.TempDir(), "web")
	for _, name := range []string{"dashboard", "client"} {
		if err := os.CopyFS(filepath.Join(root, name), os.DirFS(source)); err != nil {
			t.Fatal(err)
		}
	}
	admin, shop := filepath.Join(web, adminFolder), filepath.Join(web, shopFolder)
	plant(t, admin, "index.html", filepath.Join("assets", "index-Cyac2MAt.js.gz"))
	refusesForeign(t, shop, []string{shop}, func() error { return buildWebsites(sources{apiward: root, fetch: root}, web) })
}

// A web folder that is a link leads outside the launcher's home, where a page
// of another website looks like an earlier build.
func TestBuildWebsitesRefusesALinkedWebFolder(t *testing.T) {
	// Serial: websiteBuild sets PATH.
	source, outside := websiteBuild(t), t.TempDir()
	plant(t, filepath.Join(outside, shopFolder), "index.html")
	before := contents(t, outside)
	web := filepath.Join(t.TempDir(), "web")
	if err := os.Symlink(outside, web); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("os.Symlink: %v", err)
		}
		t.Fatal(err)
	}
	shop := filepath.Join(web, shopFolder)
	if err := buildWebsites(sources{apiward: source, fetch: source}, web); err == nil {
		t.Error("buildWebsites followed the link")
	}
	if err := buildWebsite(source, shop); err == nil {
		t.Error("buildWebsite followed the link")
	}
	if after := contents(t, outside); !maps.Equal(before, after) {
		t.Errorf("the other website changed from %v to %v", before, after)
	}
}

func TestCertsRefuseAForeignFolder(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "certs")
	folders := map[string]map[string][]byte{"fetch": {caFile: []byte("ca")}, "gateway": {caFile: []byte("ca")}}
	write := func() error { return writeFolders(out, folders) }
	refusesForeign(t, out, []string{asideFolder(out), stagedFolder(out)}, write)
	plant(t, stagedFolder(out), filepath.Join("fetch", caFile))
	if err := write(); err != nil {
		t.Fatalf("a stopped run's own files: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "gateway", caFile)); err != nil {
		t.Fatal(err)
	}
}

func TestBuiltWebsiteKnowsOnlyBuiltNames(t *testing.T) {
	t.Parallel()
	for path, own := range map[string]bool{
		"index.html":                       true,
		"assets/index-kEBAVhYH.css":        true,
		"assets/favicon-Br0ATbwm.svg":      true,
		"assets/geist-mono-XN7g48iV.woff2": true,
		"assets/photo.webp":                false,
		"assets/notes-Br0ATbwm.txt":        false,
		"index-Cyac2MAt.js":                false,
		"assets/index.html":                false,
	} {
		if got := builtWebsite(filepath.FromSlash(path), false); got != own {
			t.Errorf("builtWebsite(%s) = %t, want %t", path, got, own)
		}
	}
	if !builtWebsite("assets", true) || builtWebsite("backup", true) {
		t.Error("assets must be the only folder of a build")
	}
}
