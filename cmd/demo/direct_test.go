// Tests of the choice between the gateway's assertion and direct access:
// the APIs answer direct requests only when -direct asks for it.

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeySetFollowsTheDirectChoice(t *testing.T) {
	cases := []struct {
		name    string
		direct  bool
		present bool
		keySet  bool
		refused bool
		notice  bool
		checks  hostChecks
	}{
		{"key set required", false, true, true, false, false, gatewayChecks},
		{"missing key set refused", false, false, false, true, false, gatewayChecks},
		{"direct without key set", true, false, false, false, true, noChecks},
		{"direct ignores key set", true, true, false, false, true, noChecks},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.present {
				if err := os.WriteFile(filepath.Join(dir, assertionSetFile), []byte("{}"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			access, err := accessFor(dir, c.direct, &out)
			if (err != nil) != c.refused {
				t.Fatalf("refused = %v, want %v", err, c.refused)
			}
			if c.refused && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("refusal is not the missing key set: %v", err)
			}
			if !c.refused && access.checks != c.checks {
				t.Errorf("checks = %v, want %v", access.checks, c.checks)
			}
			wantKeySet := ""
			if c.keySet {
				wantKeySet = filepath.Join(dir, assertionSetFile)
			}
			if access.keySet != wantKeySet {
				t.Errorf("key set = %q, want %q", access.keySet, wantKeySet)
			}
			if strings.Contains(out.String(), "standalone (unprotected)") != c.notice {
				t.Errorf("notice = %q, want standalone (unprotected): %v", out.String(), c.notice)
			}
		})
	}
}
