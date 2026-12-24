// A deployment whose database was restored: the launch that meets the recovery
// forgets the confirmed baseline, and later launches keep the policy that an
// administrator put in force. The whole cycle runs against the real gateway.

package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAdmissionForgetsTheMarkerOnlyInRecovery(t *testing.T) {
	t.Parallel()
	for status, kept := range map[string]bool{"ready": true, "bootstrap_locked": true, recoveryState: false} {
		c := newChildren(t.TempDir())
		if err := markConfirmed(c.dir); err != nil {
			t.Fatal(err)
		}
		log := &gatewayLog{path: filepath.Join(c.dir, logFile(gatewayChild))}
		if err := os.WriteFile(log.path, []byte(`{"msg":"protected admission","admission":"`+status+`"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got, _, err := c.awaitAdmission(t.Context(), log, time.Now().Add(promptBound))
		if err != nil || got != status {
			t.Fatalf("admission %q: %q %v", status, got, err)
		}
		if confirmed, err := baselineConfirmed(c.dir); err != nil || confirmed != kept {
			t.Errorf("admission %q: marker kept %t (%v), want %t", status, confirmed, err, kept)
		}
	}
}

// ownPolicy is policy without its last operation and permits, so its document
// is neither the baseline nor the launcher's deny-all.
func ownPolicy(policy map[string]any) map[string]any {
	own := maps.Clone(policy)
	operations := mapSlice(policy, "operations")
	own["operations"] = operations[:len(operations)-1]
	own["permits"] = []any{}
	return own
}

// operate runs one operator command of the stopped gateway on state's test
// settings. Its output can hold a secret, so a failure prints it only when it
// holds none.
func operate(t *testing.T, gateway, state string, args ...string) string {
	t.Helper()
	command := exec.Command(gateway, append([]string{args[0], "--config", filepath.Join(state, "gateway-test.json")}, args[1:]...)...)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("apiward %s: %v\n%s", args[0], err, output)
	}
	return string(output)
}

func TestRestoreKeepsTheAdministratorsPolicy(t *testing.T) {
	t.Parallel()
	gateway := buildGateway(t)
	state, install := demoInstall(t, gateway)
	if err := checkDemo(state); err != nil {
		t.Fatalf("a new deployment is not identified: %v", err)
	}
	secret, err := enrolmentSecret(install)
	if err != nil {
		t.Fatal(err)
	}
	host := "127.0.0.63"
	start := func(want string) (*children, *adminClient) {
		running, offset := runGateway(t, gateway, state, host, nil)
		log := &gatewayLog{path: filepath.Join(state, logFile(gatewayChild)), offset: offset}
		status, _, err := running.awaitAdmission(t.Context(), log, time.Now().Add(30*time.Second))
		if err != nil || status != want {
			t.Fatalf("admission %q (%v), want %q", status, err, want)
		}
		return running, adminAt(host + ":9441")
	}
	stop := func(running *children) {
		if err := running.stop(); err != nil {
			t.Fatalf("stopping the gateway: %v", err)
		}
	}
	password := "Vq7#Zx9!Vq7#Zx9!"
	ask := func() (string, error) { return password, nil }

	running, admin := start("bootstrap_locked")
	// The gateway refuses the common password and still takes the secret after it.
	if err := bootstrapGateway(admin, state, secret, "demon1q2w3e4r5t", ask); err != nil {
		t.Fatalf("enrolling after a refused password: %v", err)
	}
	if err := markConfirmed(state); err != nil {
		t.Fatal(err)
	}
	stop(running)
	backup := filepath.Join(filepath.Dir(state), "backup.db")
	operate(t, gateway, state, "backup", "--output", backup)
	operate(t, gateway, state, "restore", "--backup", backup)
	enrolment := strings.TrimSpace(operate(t, gateway, state, "enrol", "--admin", upAdmin, "--permissions", "read,read_history,manage_subjects,manage_policy"))
	secret = enrolment[strings.LastIndex(enrolment, " ")+1:]

	_, admin = start(recoveryState)
	if confirmed, err := baselineConfirmed(state); err != nil || confirmed {
		t.Fatalf("the marker of the replaced database is still there (%v)", err)
	}
	if _, err := admin.enrolChosen(secret, password, ask); err != nil {
		t.Fatal(err)
	}
	if err := admin.signIn(password); err != nil {
		t.Fatal(err)
	}
	staged, err := admin.stage(marshal(ownPolicy(denyAll(baselinePolicy(resolved)))), genesisRevision)
	if err != nil {
		t.Fatal(err)
	}
	base := map[string]any{"candidate": staged.ID, "checksum": staged.Checksum}
	if _, _, err := admin.send(http.MethodPost, "/admin/recovery-base", marshal(base), nil, http.StatusOK); err != nil {
		t.Fatal(err)
	}
	keeps := func(name string) {
		t.Helper()
		before, err := admin.authority()
		if err != nil {
			t.Fatal(err)
		}
		if err := admin.finishBaseline(state); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if after, err := admin.authority(); err != nil || after != before {
			t.Fatalf("%s changed: %+v, before %+v (%v)", name, after, before, err)
		}
	}
	keeps("the administrator's recovery base")

	// The administrator's own publication on that base, made as the Dashboard makes it.
	own := t.TempDir()
	if err := os.WriteFile(filepath.Join(own, baselineFile), indented(ownPolicy(baselinePolicy(resolved))), 0o600); err != nil {
		t.Fatal(err)
	}
	header, reply, err := admin.send(http.MethodGet, policyPath, nil, nil, http.StatusOK)
	if err != nil {
		t.Fatal(err)
	}
	var current revision
	if err := json.Unmarshal(reply, &current); err != nil {
		t.Fatal(err)
	}
	if err := admin.activateBaseline(own, header.Get("ETag"), current.ID); err != nil {
		t.Fatal(err)
	}
	keeps("the administrator's publication")
}
