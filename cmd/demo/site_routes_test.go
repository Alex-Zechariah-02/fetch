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
	routes := map[string]bool{}
	for _, found := range regexp.MustCompile(`path === '([^']+)'`).FindAllStringSubmatch(source, -1) {
		compared[found[1]] = true
		routes[found[1]] = true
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
		routes[found[1]] = true
	}
	prefixed := map[string]bool{}
	for _, route := range sitePrefixes {
		prefixed[route.prefix] = true
	}
	if !maps.Equal(matched, prefixed) {
		t.Errorf("prefixes %v, client matches %v", slices.Sorted(maps.Keys(prefixed)), slices.Sorted(maps.Keys(matched)))
	}

	// A client route written another way stays unseen by the two expressions
	// above: every '/'-starting literal inside Route must be one they found.
	start := strings.Index(source, "function Route(")
	if start < 0 {
		t.Fatal("client/src/app/app.tsx has no function Route")
	}
	body := source[start:]
	if end := strings.Index(body, "\nfunction "); end > 0 {
		body = body[:end]
	}
	for _, found := range regexp.MustCompile("['\"`](/[^'\"`]*)").FindAllStringSubmatch(body, -1) {
		if !routes[found[1]] {
			t.Errorf("Route writes %s in a form this test does not read", found[1])
		}
	}
}

// The browser tests' pageRoutes visit each client route: every exact page
// and at least one path under every prefix, and nothing the website
// refuses.
func TestSiteRoutesMatchTheBrowserTests(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "client", "e2e", "env.ts"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`pageRoutes = \[([^]]*)\]`).FindStringSubmatch(string(data))
	if block == nil {
		t.Fatal("pageRoutes not found in client/e2e/env.ts")
	}
	var visited []string
	for _, found := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(block[1], -1) {
		visited = append(visited, found[1])
	}
	longer := func(route, prefix string) bool {
		return strings.HasPrefix(route, prefix) && len(route) > len(prefix)
	}
	seen := map[string]bool{}
	for _, route := range visited {
		seen[route] = true
	}
	for _, page := range sitePages {
		if !seen[page] {
			t.Errorf("the browser tests never visit %s", page)
		}
	}
	for _, site := range sitePrefixes {
		if !slices.ContainsFunc(visited, func(route string) bool { return longer(route, site.prefix) }) {
			t.Errorf("the browser tests visit nothing under %s", site.prefix)
		}
	}
	served := map[string]bool{}
	for _, page := range sitePages {
		served[page] = true
	}
	for _, route := range visited {
		if !served[route] && !slices.ContainsFunc(sitePrefixes, func(site siteRoute) bool { return longer(route, site.prefix) }) {
			t.Errorf("the browser tests visit %s, which the website does not serve", route)
		}
	}
}
