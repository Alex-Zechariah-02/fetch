// Demo migrate: moves the Fetch APIs behind APIWard from their OpenAPI
// descriptions, the way a team brings an existing application to a gateway.

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
)

// migrate imports every <service>.openapi.yaml in openapi/ with the gateway's
// policy import-openapi, one API after another onto a base that holds only
// the upstreams, the roles and the shop's pages, and writes the result to a
// new file for an administrator to stage, review and confirm in the
// Dashboard. The import takes no roles or rate limits from a description:
// the administrator sets them before confirming.
func migrate(args []string) (err error) {
	set := flag.NewFlagSet("migrate", flag.ContinueOnError)
	apiward := set.String("apiward", "", "APIWard checkout that builds the gateway (default: ../apiward beside this repository)")
	out := set.String("out", "", "new policy file to write")
	specs := set.String("openapi", "", "folder of the <service>.openapi.yaml descriptions (default: this repository's openapi folder)")
	fetchIP := set.String("fetch", "", "for a gateway host of a two-host setup: the Fetch host's IP address")
	if err := set.Parse(args); err != nil {
		return err
	}
	if set.NArg() != 0 || *out == "" {
		return errors.New("migrate takes -out and optionally -apiward, -openapi and -fetch\n" + usage)
	}
	if _, err := os.Lstat(*out); err == nil {
		return fmt.Errorf("%s already exists; name a new file", *out)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	baseline, state := baselinePolicy(resolved), "<home>/state"
	if *fetchIP != "" {
		fetch, err := netip.ParseAddr(*fetchIP)
		if err != nil || fetch.IsUnspecified() {
			return errors.New("-fetch must be the Fetch host's IP address")
		}
		baseline, state = deployedBaseline(resolved, fetch), "<home>/gateway"
	}
	source, err := findSources(*apiward)
	if err != nil {
		return err
	}
	if *specs == "" {
		*specs = filepath.Join(source.fetch, "openapi")
	}
	work, err := os.MkdirTemp("", "fetch-migrate-")
	if err != nil {
		return err
	}
	defer func() {
		if removeErr := os.RemoveAll(work); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()
	gateway := filepath.Join(work, executable("apiward"))
	// #nosec G204 -- builds apiward into a private temporary directory
	build := exec.Command("go", "build", "-o", gateway, "./cmd/apiward")
	build.Dir = source.apiward
	if log, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("building the gateway: %w\n%s", err, log)
	}
	result, err := importDescriptions(gateway, *specs, baseline, work)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(result)
	if err != nil {
		return err
	}
	// The early check only spares a slow import; a file made meanwhile is
	// still never overwritten.
	if err := writeNewFile(*out, data); err != nil {
		return err
	}
	fmt.Printf("Wrote %s. Stage it with: go run ./cmd/demo policy stage -dir %s -file %s\n", *out, state, *out)
	fmt.Println("Then, in the Dashboard, give each operation its roles and rate limit, review the change and confirm it.")
	return nil
}

// importDescriptions imports the description of every Fetch API in specs onto
// the migration base of baseline, in work, and returns the final policy file.
// Each step's report stays in work; a refused operation stops the migration.
func importDescriptions(gateway, specs string, baseline map[string]any, work string) (string, error) {
	current := filepath.Join(work, "base.json")
	// Only this user reads the base: 0600 inside the 0700 folder MkdirTemp made.
	if err := os.WriteFile(current, indented(migrationBase(baseline)), 0o600); err != nil {
		return "", err
	}
	for _, service := range resolved.services {
		next := filepath.Join(work, service.name+".json")
		report := filepath.Join(work, service.name+"-report.json")
		// #nosec G204 -- runs the built apiward binary over fixed OpenAPI specs
		cmd := exec.Command(gateway, "policy", "import-openapi", "--spec", filepath.Join(specs, service.name+".openapi.yaml"),
			"--api", service.name, "--upstream", service.name+"-svc", "--base", current, "--out", next, "--report", report)
		output, err := cmd.CombinedOutput()
		fmt.Print(string(output))
		// 0: every operation mapped; 2: written with widened targets, which
		// the baseline's wildcard targets are. Any refusal fails below.
		if code := cmd.ProcessState.ExitCode(); code != 0 && code != 2 {
			return "", fmt.Errorf("importing %s: %w", service.name, err)
		}
		if err := checkNoneRefused(report); err != nil {
			return "", fmt.Errorf("importing %s: %w", service.name, err)
		}
		current = next
	}
	return current, nil
}

// migrationBase is the baseline without the five Fetch APIs: their upstreams,
// the roles and the shop's public pages stay, so the shop loads before any
// API is imported.
func migrationBase(baseline map[string]any) map[string]any {
	base := make(map[string]any, len(baseline))
	maps.Copy(base, baseline)
	var apis []map[string]any
	for _, api := range mapSlice(baseline, "apis") {
		if api["id"] == "web" {
			apis = append(apis, api)
		}
	}
	var operations []map[string]any
	for _, op := range mapSlice(baseline, "operations") {
		if op["api"] == "web" {
			operations = append(operations, op)
		}
	}
	base["apis"], base["operations"], base["permits"] = apis, operations, []map[string]any{}
	return base
}

func checkNoneRefused(name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var report struct {
		Refused *[]json.RawMessage `json:"refused"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return fmt.Errorf("reading the import report: %w", err)
	}
	if report.Refused == nil {
		return errors.New("the import report has no refused list")
	}
	if len(*report.Refused) > 0 {
		refused, err := json.Marshal(*report.Refused)
		if err != nil {
			return fmt.Errorf("encoding the refused operations: %w", err)
		}
		return fmt.Errorf("%d operations refused: %s", len(*report.Refused), refused)
	}
	return nil
}
