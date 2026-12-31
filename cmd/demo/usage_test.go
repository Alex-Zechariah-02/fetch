// The usage text against the program: it names every command, subcommand and
// flag that demo accepts, and no other. The flags come from each command's
// own -h, which the test binary answers when it runs again as demo.

package main

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// runAsDemo in the environment makes the test binary the demo program itself.
const runAsDemo = "FETCH_TEST_RUN_AS_DEMO"

// TestMain runs demo in a child of TestUsageMatchesTheProgram, where main
// exits, the stand-in installer when a launcher runs the test binary as its
// gateway, and the tests otherwise. It removes the program that they shared.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "install" {
		standInstall()
	}
	if os.Getenv(runAsDemo) != "" {
		main()
	}
	m.Run()
	if err := os.RemoveAll(built); err != nil {
		panic(err)
	}
}

var (
	// A usage line is a command, perhaps a subcommand, its arguments and, after three spaces, a note.
	usageLine = regexp.MustCompile(`^  demo ([a-z]+(?: [a-z]+)?)(.*?)(?:   \(.*\))?$`)
	usageFlag = regexp.MustCompile(`[ \[]-([a-z-]+)`)
	// The flag package starts each flag with two spaces and its description with four.
	helpFlag = regexp.MustCompile(`(?m)^  -([a-z-]+)`)
)

func TestUsageMatchesTheProgram(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string][]string{}
	for _, line := range strings.Split(usage, "\n")[1:] {
		parts := usageLine.FindStringSubmatch(line)
		if parts == nil {
			t.Fatalf("usage line %q names no command", line)
		}
		documented[parts[1]] = append(documented[parts[1]], flagNames(usageFlag, parts[2])...)
	}
	var accepted []string
	for name := range commands() {
		if len(actions(name)) == 0 {
			accepted = append(accepted, name)
		}
		for _, action := range actions(name) {
			accepted = append(accepted, name+" "+action)
		}
	}
	slices.Sort(accepted)
	if named := slices.Sorted(maps.Keys(documented)); !slices.Equal(named, accepted) {
		t.Errorf("usage names the commands %q, the program accepts %q", named, accepted)
	}
	for _, name := range accepted {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			child := exec.CommandContext(t.Context(), binary, append(strings.Fields(name), "-h")...)
			child.Env = append(os.Environ(), runAsDemo+"=1")
			output, err := child.CombinedOutput()
			// A command without a flag set refuses -h as an argument, with status 1.
			var exit *exec.ExitError
			if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
				t.Fatalf("demo %s -h: %v\n%s", name, err, output)
			}
			got, want := normal(documented[name]), normal(flagNames(helpFlag, string(output)))
			if !slices.Equal(got, want) {
				t.Errorf("usage names the flags %q, demo %s -h prints %q", got, name, want)
			}
		})
	}
}

func flagNames(pattern *regexp.Regexp, text string) []string {
	var names []string
	for _, match := range pattern.FindAllStringSubmatch(text, -1) {
		names = append(names, match[1])
	}
	return names
}

// normal sorts names and drops repeats: several usage lines share a flag.
func normal(names []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(names)))
}
