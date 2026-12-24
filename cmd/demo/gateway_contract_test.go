// The facts the demo command takes from the real gateway program, checked
// against a gateway built from the checkout beside this repository: the
// trusted-key limit of gateway.jwt.keys, the enrolment line of the install
// output, and the later admission changes in the process log.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGatewayTakesTheDemoKeyLimit runs the real gateway's jwks command on a
// settings file holding the demo's trusted-key limit and on one holding a
// key more: the gateway's own limit must agree with maxTrusted.
func TestGatewayTakesTheDemoKeyLimit(t *testing.T) {
	t.Parallel()
	gateway := buildGateway(t)
	state, _ := demoInstall(t, gateway)
	data, err := os.ReadFile(filepath.Join(state, configFile))
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	control, ok := settings["gateway"].(map[string]any)
	if !ok {
		t.Fatal("gateway.json has no gateway section")
	}
	jwt, ok := control["jwt"].(map[string]any)
	if !ok {
		t.Fatal("gateway.json has no jwt section")
	}
	trusted, ok := jwt["keys"].([]any)
	if !ok || len(trusted) == 0 {
		t.Fatal("gateway.json has no trusted keys")
	}
	first, ok := trusted[0].(map[string]any)
	if !ok {
		t.Fatal("the first trusted key is not an object")
	}
	for _, test := range []struct {
		count int
		code  int
		want  string
	}{
		{maxTrusted, 0, ""},
		{maxTrusted + 1, 1, "gateway.jwt.keys must contain"},
	} {
		keys := make([]any, test.count)
		for i := range keys {
			entry := maps.Clone(first)
			entry["kid"] = fmt.Sprintf("k%d", i+1)
			keys[i] = entry
		}
		jwt["keys"] = keys
		file := filepath.Join(state, fmt.Sprintf("gateway-%d.json", test.count))
		if err := os.WriteFile(file, indented(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(gateway, "jwks", "--config", file)
		out, runErr := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != test.code {
			t.Fatalf("%d trusted keys: jwks exited %v, want exit %d", test.count, runErr, test.code)
		}
		if test.want != "" && !strings.Contains(string(out), test.want) {
			t.Fatalf("%d trusted keys: the refusal lacks %q", test.count, test.want)
		}
	}
}

// TestEnrolmentSecretReadsTheInstallOutput gives enrolmentSecret the real
// output of apiward install: the line's wording is the contract.
func TestEnrolmentSecretReadsTheInstallOutput(t *testing.T) {
	t.Parallel()
	_, install := demoInstall(t, buildGateway(t))
	secret, err := enrolmentSecret(install)
	// The secret is one word: text after the secret on its line would enter the sign-in.
	if err != nil || len(strings.Fields(secret)) != 1 || secret != strings.TrimSpace(secret) {
		t.Fatalf("the real install output gave no single enrolment secret: %v", err)
	}
}

// TestAdmissionReadsTheGatewayLog runs the real gateway on a deliberately
// small refuse-full audit log and requests until it fills: the "audit log
// full" message is a later admission change, reported as demo run reports it.
func TestAdmissionReadsTheGatewayLog(t *testing.T) {
	t.Parallel()
	gateway := buildGateway(t)
	state, _ := demoInstall(t, gateway)
	host := "127.0.0.61"
	// An archive folder would take full files away while the requests fill the
	// next one, and the log might never be full: a file stands in its place.
	blocked := filepath.Join(filepath.Dir(state), "archive")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	running, offset := runGateway(t, gateway, state, host, map[string]any{
		"audit_max_bytes": 4096, "audit_max_files": 2, "audit_when_full": "refuse",
		"audit_archive": blocked, "audit_compress": false,
	})
	log := &gatewayLog{path: filepath.Join(state, logFile(gatewayChild)), offset: offset}
	var status string
	var rest []logEvent
	deadline := time.Now().Add(30 * time.Second)
	for status == "" {
		events, err := log.next()
		if err != nil {
			t.Fatal(err)
		}
		status, rest = admission(events)
		if status != "" {
			break
		}
		select {
		case result := <-running.exited:
			t.Fatalf("the gateway exited before its admission status: %v", result.err)
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("the gateway did not report its admission status; see %s", log.path)
		}
	}
	if status != "bootstrap_locked" {
		t.Fatalf("admission status %q, want bootstrap_locked", status)
	}
	auditFull := "gateway: audit log full; protected admission refused"
	seen := func(events []logEvent) bool {
		for _, line := range admissionChanges(events) {
			if strings.HasPrefix(line, auditFull) {
				return true
			}
		}
		return false
	}
	full := seen(rest)
	if !full {
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
		defer client.CloseIdleConnections()
		// The gateway writes and syncs its audit log beside the requests, so the
		// time bounds the wait: a busy disk can hold the writer longer than any
		// number of requests takes.
		for deadline = time.Now().Add(30 * time.Second); !full; {
			if time.Now().After(deadline) {
				// Another state of the log than full gives no message here; the gateway's own log names it.
				output, err := os.ReadFile(log.path)
				t.Fatalf("30 s of requests did not fill the small audit log: no refused-admission change (%v)\n%s", err, output)
			}
			response, err := client.Get("http://" + host + ":9440/orders/mine")
			if err != nil {
				t.Fatalf("GET /orders/mine: %v", err)
			}
			if _, err := io.Copy(io.Discard, response.Body); err != nil {
				t.Fatal(err)
			}
			if err := response.Body.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case result := <-running.exited:
				t.Fatalf("the gateway exited before its log was full: %v", result.err)
			case <-time.After(10 * time.Millisecond):
			}
			events, err := log.next()
			if err != nil {
				t.Fatal(err)
			}
			full = seen(events)
		}
	}
	// The remedy the message names is the operator's: moved rotated files
	// free the folder, so the log's closing writes and the stop complete.
	away := filepath.Join(filepath.Dir(state), "moved")
	if err := os.Mkdir(away, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	stem := strings.TrimSuffix(auditFile, filepath.Ext(auditFile)) + "-"
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, stem) || !strings.HasSuffix(name, filepath.Ext(auditFile)) {
			continue
		}
		if err := os.Rename(filepath.Join(state, name), filepath.Join(away, name)); err != nil {
			t.Fatal(err)
		}
	}
}

// runGateway starts the gateway on the demonstration in state until the test
// ends, with changes made to its gateway settings. The gateway refuses port
// 0, so it listens on ports 9440 (data), 9441 (admin) and 9442 (metrics) of
// host, a loopback address no other test uses. It returns the running
// program and where its output begins in the log.
func runGateway(t *testing.T, gateway, state, host string, changes map[string]any) (*children, int64) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, configFile))
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	control, ok := settings["gateway"].(map[string]any)
	if !ok {
		t.Fatal("gateway.json has no gateway section")
	}
	maps.Copy(control, changes)
	control["admin_listen"] = host + ":9441"
	control["metrics_listen"] = host + ":9442"
	plane, ok := settings["data"].(map[string]any)
	if !ok {
		t.Fatal("gateway.json has no data section")
	}
	plane["listen"] = host + ":9440"
	file := filepath.Join(state, "gateway-test.json")
	if err := os.WriteFile(file, indented(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	running := newChildren(state)
	t.Cleanup(func() {
		if err := running.stop(); err != nil {
			t.Errorf("stopping the gateway: %v", err)
		}
	})
	offset, err := running.start(gatewayChild, gateway, "run", "--config", file)
	if err != nil {
		t.Fatal(err)
	}
	return running, offset
}

// demoInstall makes a minimal web folder beside a fresh state folder and
// creates the demonstration there with the built gateway, returning the
// state folder and the install command's output. The output holds the
// enrolment secret, so a failure never prints it.
func demoInstall(t *testing.T, gateway string) (state, install string) {
	t.Helper()
	parent := t.TempDir()
	web := filepath.Join(parent, "web")
	for _, page := range []string{adminFolder, "demo"} {
		dir := filepath.Join(web, page)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("test page"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state = filepath.Join(parent, "state")
	var out bytes.Buffer
	if err := createDemo(t.Context(), state, web, gateway, &out); err != nil {
		t.Fatalf("creating the demonstration: %v", err)
	}
	return state, out.String()
}
