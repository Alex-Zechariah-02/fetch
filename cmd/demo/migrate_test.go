// The OpenAPI descriptions import into the baseline's operations.

package main

import (
	"encoding/json"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestMigrationMatchesBaseline imports every description with the gateway,
// as demo migrate does, and requires the baseline's operations back: the same
// endpoints, targets, sign-in and body schemas, with no roles or rate limits
// taken from a description. It fails when a description drifts from the
// services or the importer refuses Fetch's own x-fetch-* members.
func TestMigrationMatchesBaseline(t *testing.T) {
	source, err := findSources("")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	gateway := filepath.Join(work, executable("apiward"))
	build := exec.CommandContext(t.Context(), "go", "build", "-C", source.apiward, "-o", gateway, "./cmd/apiward")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the gateway: %v\n%s", err, out)
	}
	// A gateway host's baseline reaches the same APIs on the Fetch host over
	// TLS; the importer must accept it as it does the local one.
	if _, err := importDescriptions(gateway, filepath.Join(source.fetch, "openapi"), deployedBaseline(resolved, netip.MustParseAddr("192.0.2.10")), t.TempDir()); err != nil {
		t.Fatalf("gateway host baseline: %v", err)
	}
	result, err := importDescriptions(gateway, filepath.Join(source.fetch, "openapi"), baselinePolicy(resolved), work)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(result)
	if err != nil {
		t.Fatal(err)
	}
	var migrated struct {
		Operations []map[string]any `json:"operations"`
		Permits    []any            `json:"permits"`
	}
	if err := json.Unmarshal(data, &migrated); err != nil {
		t.Fatal(err)
	}
	if len(migrated.Permits) != 0 {
		t.Fatalf("the migration granted roles: %v", migrated.Permits)
	}
	var baseline struct {
		Operations []map[string]any `json:"operations"`
	}
	if err := json.Unmarshal(indented(baselinePolicy(resolved)), &baseline); err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, op := range migrated.Operations {
		id, ok := op["id"].(string)
		if !ok {
			t.Fatalf("migrated operation id is %T, want string", op["id"])
		}
		got[id] = op
	}
	if len(got) != len(baseline.Operations) {
		t.Fatalf("migrated %d operations, the baseline has %d", len(got), len(baseline.Operations))
	}
	for _, want := range baseline.Operations {
		id, ok := want["id"].(string)
		if !ok {
			t.Fatalf("baseline operation id is %T, want string", want["id"])
		}
		op, found := got[id]
		if !found {
			t.Errorf("%s: not migrated", want["id"])
			continue
		}
		if op["api"] == "web" {
			continue
		}
		if op["rate"] != nil {
			t.Errorf("%s: a rate limit came from the description", want["id"])
		}
		for _, field := range []string{"api", "method", "target", "access", "auth"} {
			if op[field] != want[field] {
				t.Errorf("%s: %s is %v, the baseline has %v", want["id"], field, op[field], want[field])
			}
		}
		if body, ok := want["body"].(map[string]any); ok {
			gotBody, ok := op["body"].(map[string]any)
			if !ok {
				t.Fatalf("%s: body is %T, want an object", want["id"], op["body"])
			}
			gotSchema, err := json.Marshal(gotBody["schema"])
			if err != nil {
				t.Fatal(err)
			}
			if string(gotSchema) != mustJSON(t, body["schema"]) {
				t.Errorf("%s: body schema %s differs from the baseline", want["id"], gotSchema)
			}
		}
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The import report always lists its refusals; a report without the list is
// unreadable, not a report of none refused.
func TestCheckNoneRefusedRequiresTheList(t *testing.T) {
	for _, c := range []struct {
		name, report string
		ok           bool
	}{
		{"missing list", `{}`, false},
		{"null list", `{"refused":null}`, false},
		{"empty list", `{"refused":[]}`, true},
		{"one refused", `{"refused":[{"operation":"x"}]}`, false},
	} {
		name := filepath.Join(t.TempDir(), "report.json")
		if err := os.WriteFile(name, []byte(c.report), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkNoneRefused(name); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
