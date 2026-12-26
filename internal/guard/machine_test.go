// What the two state machine tests share: how many random sequences a normal
// run draws. A longer search: go test -run DecisionMachine -rapid.checks=20000.

package guard

import (
	"flag"
	"os"
	"testing"
)

// A normal run stays short. RAPID_CHECKS and -rapid.checks still decide: the
// one is looked for here, the other is parsed after this.
func TestMain(m *testing.M) {
	if _, chosen := os.LookupEnv("RAPID_CHECKS"); !chosen {
		if err := flag.Set("rapid.checks", "2"); err != nil {
			panic(err)
		}
	}
	m.Run()
}
