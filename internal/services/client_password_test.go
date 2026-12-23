// Client password: the shop's sign-in page and its browser steps each hold a
// copy of the seed's published demo password. This test reads each copy from
// its source and fails when it no longer equals the service's, so a changed
// password cannot leave the client and the service disagreeing.

package services

import (
	"regexp"
	"testing"
)

func TestClientPasswordMatchesTheSeed(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"account/signin.tsx", "../e2e/pages.ts"} {
		found := regexp.MustCompile(`const demoPassword = '([^']*)'`).FindStringSubmatch(clientSource(t, path))
		if found == nil {
			t.Fatalf("%s: no demoPassword", path)
		}
		if found[1] != DemoPassword {
			t.Errorf("%s: demoPassword = %q, the seed's is %q", path, found[1], DemoPassword)
		}
	}
}
