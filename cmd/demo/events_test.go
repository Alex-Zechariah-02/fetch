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
	// Checked while the log is readable, so only the number can refuse it.
	for _, last := range []int{0, maxLast + 1} {
		_, _, err := readEvents(t, "-dir", dir, "-last", strconv.Itoa(last))
		var printed strings.Builder
		if code := exitCode(err, &printed); code != 1 || !strings.Contains(printed.String(), "-last must be 1 to 10000") {
			t.Fatalf("-last %d: exit %d, %q", last, code, printed.String())
		}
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
}

// batched is an audit record of schema 9 as the gateway writes it: number n of run.
func batched(run string, n int, kind, request string) string {
	return fmt.Sprintf(`{"schema":9,"event_id":"%s-%d","time":"2026-12-26T17:11:28.3949501Z","seq":%d,"kind":"%s","request_id":"%s"}`+"\n", run, n, n, kind, request)
}

func TestEventsOfCompleteBatches(t *testing.T) {
	t.Parallel()
	const (
		first, second = "c1ac159b45d7c313", "4249ab89dde94e03"
		forwarded     = "request.forwarded"
		chain         = "audit.chain"
	)
	two := batched(first, 1, forwarded, "a") + batched(first, 2, chain, "") + batched(first, 3, forwarded, "b") + batched(first, 4, forwarded, "c") + batched(first, 5, chain, "")
	open := batched(first, 6, forwarded, "d") + batched(first, 7, forwarded, "e") + batched(first, 8, forwarded, "f")
	earlier := `{"schema":8,"event_id":"9ad91cd467ee2343-1","seq":1,"kind":"request.forwarded","request_id":"old"}` + "\n"
	for name, tc := range map[string]struct {
		log  string
		args []string
		want string // the request IDs in the order printed
		left int
	}{
		"complete batches":             {log: two, want: "a b c"},
		"open batch at the end":        {log: two + open, want: "a b c", left: 3},
		"open batch before a zero":     {log: two + open + strings.Repeat("\x00", 4096), want: "a b c", left: 3},
		"trailer without its line end": {log: strings.TrimSuffix(two, "\n"), want: "a", left: 2},
		"trailer cut before a zero":    {log: strings.TrimSuffix(two, "\n") + strings.Repeat("\x00", 4096), want: "a", left: 2},
		"last of a complete batch":     {log: two, args: []string{"-last", "1"}, want: "c"},
		"last over two batches":        {log: two, args: []string{"-last", "2"}, want: "b c"},
		"last before an open batch":    {log: two + open, args: []string{"-last", "2"}, want: "b c", left: 3},
		"batch longer than the last":   {log: open + batched(first, 9, chain, ""), args: []string{"-last", "2"}, want: "e f"},
		"short batch after a long":     {log: open + batched(first, 9, forwarded, "g") + batched(first, 10, chain, "") + batched(first, 11, forwarded, "h") + batched(first, 12, forwarded, "i") + batched(first, 13, chain, ""), args: []string{"-last", "3"}, want: "g h i"},
		"next run after a crash":       {log: open + batched(second, 1, forwarded, "x") + batched(second, 2, chain, ""), want: "x", left: 3},
		"chain of another run":         {log: open + batched(second, 1, chain, ""), left: 3},
		"two open batches":             {log: open + batched(second, 1, forwarded, "x"), left: 4},
		"request in a complete batch":  {log: two + open, args: []string{"-request", "b"}, want: "b"},
		"request in an open batch":     {log: two + open, args: []string{"-request", "e"}, left: 1},
		"earlier gateway":              {log: earlier + earlier, want: "old old"},
		"gateway after an upgrade":     {log: earlier + two + open, want: "old a b c", left: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, auditFile), []byte(tc.log), 0o600); err != nil {
				t.Fatal(err)
			}
			output, diagnostic, err := readEvents(t, append([]string{"-dir", dir}, tc.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for field := range strings.FieldsSeq(output) {
				if id, found := strings.CutPrefix(field, "request_id="); found {
					got = append(got, id)
				}
			}
			if strings.Join(got, " ") != tc.want {
				t.Errorf("printed %q, want %q", got, tc.want)
			}
			if left := fmt.Sprintf("events: left out %d events", tc.left); strings.Contains(diagnostic, "left out") != (tc.left > 0) || tc.left > 0 && !strings.Contains(diagnostic, left) {
				t.Errorf("the diagnostics are %q, want %d events left out", diagnostic, tc.left)
			}
		})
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
