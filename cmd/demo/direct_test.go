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
	}{
		{"key set required", false, true, true, false, false},
		{"missing key set refused", false, false, false, true, false},
		{"direct without key set", true, false, false, false, true},
		{"direct ignores key set", true, true, false, false, true},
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
			keySet, err := keySetFor(dir, c.direct, &out)
			if (err != nil) != c.refused {
				t.Fatalf("refused = %v, want %v", err, c.refused)
			}
			if c.refused && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("refusal is not the missing key set: %v", err)
			}
			if (keySet != "") != c.keySet {
				t.Errorf("key set = %q, want one: %v", keySet, c.keySet)
			}
			if strings.Contains(out.String(), "standalone (unprotected)") != c.notice {
				t.Errorf("notice = %q, want standalone (unprotected): %v", out.String(), c.notice)
			}
		})
	}
}
