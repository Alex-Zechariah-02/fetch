// The demo baseline round-trips through the gateway's OpenAPI policy
// commands without change.

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	policydoc "github.com/Alex-Zechariah-02/apiward/policy"
)

// TestBaselineRoundTrip exports each API of the demo baseline as OpenAPI with
// the gateway's policy commands and imports it back onto the same baseline;
// the canonical policy must not change and the import must map everything.
func TestBaselineRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gateway := buildGateway(t)
	base := filepath.Join(dir, "baseline.json")
	if err := os.WriteFile(base, indented(baselinePolicy(resolved)), 0600); err != nil {
		t.Fatal(err)
	}
	want := canonical(t, base)
	baseline, err := policydoc.Decode(indented(baselinePolicy(resolved)))
	if err != nil {
		t.Fatal(err)
	}
	for i, api := range baseline.APIs {
		file := func(name string) string { return filepath.Join(dir, fmt.Sprintf("%d-%s", i, name)) }
		// An export exits 2 when it rewrote operations to fit OpenAPI.
		policyCommand(t, gateway, []int{0, 2}, "export-openapi", "--policy", base, "--api", api.ID, "--out", file("spec.json"), "--report", file("export.json"))
		policyCommand(t, gateway, []int{0}, "import-openapi", "--spec", file("spec.json"), "--api", api.ID, "--upstream", api.Upstream,
			"--base", base, "--with-permits", "--out", file("policy.json"), "--report", file("import.json"))
		if got := canonical(t, file("policy.json")); !bytes.Equal(got, want) {
			t.Fatalf("%s: round trip changed the baseline:\n%s", api.ID, got)
		}
	}
}

// built is the folder of the shared gateway program, once a test needed it.
var built string

// gateway builds the gateway from the APIWard checkout beside this repository, once
// for all tests, and gives the program's path.
var gateway = sync.OnceValues(func() (string, error) {
	source, err := findSources("")
	if err != nil {
		return "", err
	}
	if built, err = os.MkdirTemp("", "fetch-demo-gateway-"); err != nil {
		return "", err
	}
	program := filepath.Join(built, executable("apiward"))
	if out, err := exec.Command("go", "build", "-C", source.apiward, "-o", program, "./cmd/apiward").CombinedOutput(); err != nil {
		return "", fmt.Errorf("building the gateway: %w\n%s", err, out)
	}
	return program, nil
})

func buildGateway(t *testing.T) string {
	t.Helper()
	program, err := gateway()
	if err != nil {
		t.Fatal(err)
	}
	return program
}

// policyCommand runs one gateway policy command, which must exit with one of
// codes: for an import, 0 means every operation was mapped.
func policyCommand(t *testing.T, gateway string, codes []int, args ...string) {
	t.Helper()
	cmd := exec.Command(gateway, append([]string{"policy"}, args...)...)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || !slices.Contains(codes, cmd.ProcessState.ExitCode()) {
		t.Fatalf("%s: %v\n%s", args[0], err, out)
	}
}

// canonical returns the canonical encoding of the policy file at name.
func canonical(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	p, err := policydoc.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := policydoc.Encode(p)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}
