// The shop's client routes live in sitePages and sitePrefixes, which the
// website serves and the policy reads, and again in the client's Route
// table. The test pins the Go tables to the client source, so a route that
// exists on one side only fails here.

package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSiteRoutesMatchTheClient(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "client", "src", "app", "app.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)

	compared := map[string]bool{}
	for _, found := range regexp.MustCompile(`path === '([^']+)'`).FindAllStringSubmatch(source, -1) {
		compared[found[1]] = true
	}
	pages := map[string]bool{}
	for _, page := range sitePages {
		pages[page] = true
	}
	if !maps.Equal(compared, pages) {
		t.Errorf("pages %v, client compares %v", slices.Sorted(maps.Keys(pages)), slices.Sorted(maps.Keys(compared)))
	}

	matched := map[string]bool{}
	for _, found := range regexp.MustCompile(`match\('([^']+)'`).FindAllStringSubmatch(source, -1) {
		matched[found[1][:strings.LastIndex(found[1], "/")+1]] = true
	}
	prefixed := map[string]bool{}
	for _, route := range sitePrefixes {
		prefixed[route.prefix] = true
	}
	if !maps.Equal(matched, prefixed) {
		t.Errorf("prefixes %v, client matches %v", slices.Sorted(maps.Keys(prefixed)), slices.Sorted(maps.Keys(matched)))
	}
}
