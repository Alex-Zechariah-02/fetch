// Tests of demo events: the request events of the active audit file, what
// it says it did not search, and output larger than any pipe buffer.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func readEvents(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var output, diagnostic strings.Builder
	err := events(args, &output, &diagnostic)
	return output.String(), diagnostic.String(), err
}

func TestEventsLargeOutput(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var lines strings.Builder
	for i := range maxLast {
		fmt.Fprintf(&lines, "{\"kind\":\"request.forwarded\",\"request_id\":\"request-%05d\",\"status\":200}\n", i)
	}
	if err := os.WriteFile(filepath.Join(dir, auditFile), []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	output, _, err := readEvents(t, "-dir", dir, "-last", strconv.Itoa(maxLast))
	if err != nil || strings.Count(output, "\n") != maxLast {
		t.Fatalf("%d lines, %v", strings.Count(output, "\n"), err)
	}
}

func TestEventsActiveFileContract(t *testing.T) {
	dir := t.TempDir()
	active := filepath.Join(dir, auditFile)
	lines := `{"kind":"request.rejected","request_id":"one","stage":"JWT","authorization":"secret-value"}
{"kind":"transition.committed"}
bad complete record
{"kind":"request.forwarded","request_id":"one2","status":200}
{"kind":"request.forwarded","request_id":"two","status":200}
{"kind":"request.rejected","request_id":"one","status":403}
{"kind":`
	// The gateway's zero-filled tail, longer than the scanner's line limit.
	lines += strings.Repeat("\x00", 2<<20)
	if err := os.WriteFile(active, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(active+".1", []byte(`{"kind":"request.forwarded","request_id":"rotated"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"last", []string{"-last", "2"}, []string{"two", "one"}},
		{"request", []string{"-request", "one", "-last", "1"}, []string{"one", "one"}},
		{"missing", []string{"-request", "absent"}, nil},
		{"rotated", []string{"-request", "rotated"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"-dir", dir}, tc.args...)
			output, diagnostic, err := readEvents(t, args...)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSpace(output), "\n")
			if len(tc.want) == 0 {
				if output != "" || !strings.Contains(diagnostic, "does not establish non-arrival") {
					t.Fatalf("empty history: %q %q", output, diagnostic)
				}
			} else {
				if len(got) != len(tc.want) {
					t.Fatalf("events %q, want %v", output, tc.want)
				}
				for i, id := range tc.want {
					var requestID string
					for field := range strings.FieldsSeq(got[i]) {
						if value, found := strings.CutPrefix(field, "request_id="); found {
							requestID = value
						}
					}
					if requestID != id {
						t.Fatalf("event order %q, want %v", output, tc.want)
					}
				}
			}
			if strings.Contains(output+diagnostic, "secret-value") || !strings.Contains(diagnostic, "rotated files were not searched") || !strings.Contains(diagnostic, "skipped 2") {
				t.Fatalf("secret or inaccurate history diagnostics: %q %q", output, diagnostic)
			}
		})
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readEvents(t, "-dir", dir); err == nil {
		t.Fatal("missing active audit file was accepted")
	}
	if err := os.Mkdir(active, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readEvents(t, "-dir", dir); err == nil {
		t.Fatal("directory used as audit file was accepted")
	}
	if _, _, err := readEvents(t, "-dir", dir, "-last", "0"); err == nil {
		t.Fatal("invalid event limit was accepted")
	}
	_, _, err := readEvents(t, "-dir", dir, "-last", strconv.Itoa(maxLast+1))
	var printed strings.Builder
	if code := exitCode(err, &printed); code != 1 || !strings.Contains(printed.String(), fmt.Sprintf("1 to %d", maxLast)) {
		t.Fatalf("event limit above the maximum: exit %d, %q", code, printed.String())
	}
}

func TestEventsRefusesALinkedLog(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), auditFile)
	if err := os.WriteFile(target, []byte("{\"kind\":\"request.forwarded\",\"request_id\":\"linked\",\"status\":200}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, auditFile)); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("os.Symlink: %v", err)
		}
		t.Fatal(err)
	}
	output, _, err := readEvents(t, "-dir", dir)
	if err == nil || output != "" {
		t.Fatalf("a linked audit file: %q, %v", output, err)
	}
}
