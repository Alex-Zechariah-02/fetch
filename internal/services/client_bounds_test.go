// Client bounds: the shop app checks some inputs before it sends them, with
// copies of the services' limits. These tests read each copy from the client
// source and fail when it no longer equals the service's constant, so a
// changed limit cannot leave the browser and the service disagreeing. The
// client's copies of the service names and path prefixes are checked against
// Listeners the same way.

package services

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func clientSource(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "client", "src", filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("reading the client source: %v", err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

// clientNumber reads the number that pattern's group captures in a client
// source file; underscores are digit separators.
func clientNumber(t *testing.T, path, pattern string) int {
	t.Helper()
	found := regexp.MustCompile(pattern).FindStringSubmatch(clientSource(t, path))
	if found == nil {
		t.Fatalf("%s: nothing matches %s", path, pattern)
	}
	value, err := strconv.Atoi(strings.ReplaceAll(found[1], "_", ""))
	if err != nil {
		t.Fatalf("%s: %q is not a number: %v", path, found[1], err)
	}
	return value
}

// field matches one member of an object literal such as { line1: 100 }.
func field(name string) string {
	return `[{,]\s*` + name + `:\s*([0-9_]+)\b`
}

func TestClientBoundsMatchTheServices(t *testing.T) {
	for _, c := range []struct {
		path, pattern string
		want          int
	}{
		{"lib/basket.ts", `(?m)^export const maxQuantity = ([0-9_]+)$`, maxQuantity},
		{"lib/basket.ts", `(?m)^export const maxLines = ([0-9_]+)$`, maxItems},
		{"lib/address.ts", field("line1"), maxLine},
		{"lib/address.ts", field("line2"), maxLine},
		{"lib/address.ts", field("postcode"), postcodeLen},
		{"lib/address.ts", field("city"), maxCity},
		{"orders/checkout.tsx", `(?m)^const noteLimit = ([0-9_]+)$`, maxNote},
		{"lib/endpoints.ts", field("subjectMin"), minSubject},
		{"lib/endpoints.ts", field("subjectMax"), maxSubject},
		{"lib/endpoints.ts", field("messageMax"), maxMessage},
		{"lib/endpoints.ts", field("refMin"), minRef},
		{"lib/endpoints.ts", field("refMax"), maxRef},
		{"lib/endpoints.ts", field("minPriceSen"), minPrice},
		{"lib/endpoints.ts", field("maxPriceSen"), maxPrice},
		{"lib/endpoints.ts", field("maxStockDelta"), maxDelta},
		{"lib/messages.ts", `delivery_limit: '[^']*carrying ([0-9]+) deliveries`, maxCarried},
		{"lib/endpoints.ts", field("emailMax"), maxEmail},
		{"lib/endpoints.ts", field("passwordMax"), maxPassword},
	} {
		if got := clientNumber(t, c.path, c.pattern); got != c.want {
			t.Errorf("%s %s = %d, the service's limit is %d", c.path, c.pattern, got, c.want)
		}
	}
}

// Each input stops at its limit: the element that opens with mark carries the
// limit as its maxLength.
func TestClientInputsCarryTheirBounds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ path, mark, limit string }{
		{"account/signin.tsx", `label="Email"`, "signinLimits.emailMax"},
		{"account/signin.tsx", `label="Password"`, "signinLimits.passwordMax"},
		{"help/help.tsx", `label="What is it about?"`, "supportLimits.subjectMax"},
		{"help/help.tsx", "value={ref}", "supportLimits.refMax"},
		{"orders/checkout.tsx", `label="Street address"`, "addressLimits.line1"},
		{"orders/checkout.tsx", `label="Unit, floor or building"`, "addressLimits.line2"},
		{"orders/checkout.tsx", `label="Town or city"`, "addressLimits.city"},
		{"app/shell.tsx", `label="Street address"`, "addressLimits.line1"},
		{"app/shell.tsx", `label="Unit, floor or building"`, "addressLimits.line2"},
		{"app/shell.tsx", `label="Town or city"`, "addressLimits.city"},
		{"app/shell.tsx", `type="search"`, "searchLimits.searchMax"},
	} {
		_, element, found := strings.Cut(clientSource(t, c.path), c.mark)
		element, _, _ = strings.Cut(element, "<")
		if !found || !strings.Contains(element, "maxLength={"+c.limit+"}") {
			t.Errorf("%s: the input with %s has no maxLength of %s", c.path, c.mark, c.limit)
		}
	}
}

func TestClientPagesFitTheLimit(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..", "client", "src")
	asked := regexp.MustCompile(`[?&]limit=([0-9]+)`)
	found := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasPrefix(filepath.Ext(path), ".ts") {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, limit := range asked.FindAllStringSubmatch(clientSource(t, name), -1) {
			found++
			if size, err := strconv.Atoi(limit[1]); err != nil || size < 1 || size > maxPage {
				t.Errorf("%s asks for a page of %s, the services give 1 to %d", name, limit[1], maxPage)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found == 0 {
		t.Error("the client source names no page size")
	}
}

func TestClientStatesMatchTheOrdersService(t *testing.T) {
	list := regexp.MustCompile(`export const states = \[([^\]]*)\]`).FindStringSubmatch(clientSource(t, "lib/types.ts"))
	if list == nil {
		t.Fatal("lib/types.ts: no states list")
	}
	var offered []string
	for _, quoted := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(list[1], -1) {
		offered = append(offered, quoted[1])
	}
	accepted := states()
	if !slices.Equal(offered, accepted[:]) {
		t.Errorf("client states %q, the Orders service accepts %q", offered, accepted)
	}
}

func TestClientServicesMatchTheListeners(t *testing.T) {
	t.Parallel()
	// capture reads what pattern's group captures in a client source file.
	capture := func(path, pattern string) string {
		found := regexp.MustCompile(pattern).FindStringSubmatch(clientSource(t, path))
		if found == nil {
			t.Fatalf("%s: nothing matches %s", path, pattern)
		}
		return found[1]
	}
	var services []string
	for _, listener := range Listeners() {
		services = append(services, listener.Name)
	}

	var named []string
	for _, key := range regexp.MustCompile(`(?m)^\s*(\w+):`).FindAllStringSubmatch(capture("lib/api.ts", `(?s)const serviceNames[^{]*\{(.*?)\n\}`), -1) {
		named = append(named, key[1])
	}
	if !sameSet(named, services) {
		t.Errorf("lib/api.ts names the services %q, Listeners has %q", named, services)
	}

	answered := strings.Split(capture("dev/mock.ts", `const apiPath = /\^\\/\(([^)]*)\)`), "|")
	if !sameSet(answered, services) {
		t.Errorf("dev/mock.ts answers for %q, Listeners has %q", answered, services)
	}

	proxied, err := regexp.Compile(capture("../vite.config.ts", `'(\^[^']+)': \{ target`))
	if err != nil {
		t.Fatalf("vite.config.ts proxy: %v", err)
	}
	for _, name := range services {
		if !proxied.MatchString("/" + name + "/x") {
			t.Errorf("vite.config.ts does not proxy /%s/x", name)
		}
	}
	pages := regexp.MustCompile(`(?:path === |match\()'([^']+)'`).FindAllStringSubmatch(clientSource(t, "app/app.tsx"), -1)
	if len(pages) == 0 {
		t.Fatal("app/app.tsx: no pages")
	}
	for _, page := range pages {
		if proxied.MatchString(page[1]) {
			t.Errorf("vite.config.ts proxies the shop's page %s", page[1])
		}
	}
}
