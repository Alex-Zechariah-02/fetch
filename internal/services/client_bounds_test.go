// Client bounds: the shop app checks some inputs before it sends them, with
// copies of the services' limits. These tests read each copy from the client
// source and fail when it no longer equals the service's constant, so a
// changed limit cannot leave the browser and the service disagreeing.

package services

import (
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
	return `[{,]\s*` + name + `: ([0-9_]+)\b`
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
		{"account/signin.tsx", `label="Email"[^\n]*maxLength=\{([0-9]+)\}`, maxEmail},
		{"account/signin.tsx", `label="Password"[^\n]*maxLength=\{([0-9]+)\}`, maxPassword},
	} {
		if got := clientNumber(t, c.path, c.pattern); got != c.want {
			t.Errorf("%s %s = %d, the service's limit is %d", c.path, c.pattern, got, c.want)
		}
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
