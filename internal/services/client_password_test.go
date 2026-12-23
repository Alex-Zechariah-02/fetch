// Client password: the shop's sign-in page and its browser steps each hold a
// copy of the seed's published demo password. This test reads each copy from
// its source and fails when it no longer equals the service's, so a changed
// password cannot leave the client and the service disagreeing.
// The development stand-in (dev/seed.ts) holds the same copy.

package services

import (
	"regexp"
	"testing"
)

func TestClientPasswordMatchesTheSeed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ path, pattern string }{
		{"account/signin.tsx", `const demoPassword = '([^']*)'`},
		{"../e2e/pages.ts", `const demoPassword = '([^']*)'`},
		{"dev/seed.ts", `export const password = '([^']*)'`},
	} {
		found := regexp.MustCompile(c.pattern).FindStringSubmatch(clientSource(t, c.path))
		if found == nil {
			t.Fatalf("%s: no password constant", c.path)
		}
		if found[1] != DemoPassword {
			t.Errorf("%s: password = %q, the seed's is %q", c.path, found[1], DemoPassword)
		}
	}
}
