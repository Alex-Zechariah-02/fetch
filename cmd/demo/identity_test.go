// The demonstration identity names the file that changed and demo rebind
// accepts it; a reused deployment is checked against this run; a retired
// key's files from keys rotate are deleted; the default home is a data folder.

package main

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestRebindAcceptsAChangedSettingsFile(t *testing.T) {
	dir := operatorTestState(t)
	if err := os.WriteFile(filepath.Join(dir, configFile), []byte(`{"gateway":{"jwt":{"keys":[]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var refused *rebindable
	if err := checkDemo(dir); err == nil || !errors.Is(err, errConfigChanged) || !errors.As(err, &refused) || refused.dir != dir {
		t.Fatalf("changed settings: %v", err)
	}
	if err := rebind([]string{"-dir", dir}); err != nil {
		t.Fatal(err)
	}
	if err := checkDemo(dir); err != nil {
		t.Fatalf("after rebind: %v", err)
	}
	// Another directory's identity is never rebound.
	moved := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := rebind([]string{"-dir", moved}); err == nil || !errors.Is(err, errNotRebinding) {
		t.Fatalf("moved directory: %v", err)
	}
}

func TestOperatorLockRefusesASecondHolder(t *testing.T) {
	dir := operatorTestState(t)
	lock, err := lockDemo(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := changeKeys(dir, newAdminClient(), "rotate", ""); err == nil || !errors.Is(err, errDemoLock) {
		t.Fatalf("a second key change: %v", err)
	}
}

func TestRemoveRetiredDeletesOnlyRotatedFiles(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	writeKeys(t, dir)
	for _, name := range []string{"partner-key.pem", "partner.pem", "issuer.pem"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("key"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for kid, public := range map[string]string{stoppedKid: stoppedKid + ".pem", "partner": "partner.pem", "setup": "issuer.pem"} {
		operation := pending{Action: "retire", Kid: kid, Public: filepath.Join(dir, public)}
		if err := operation.recordPair(dir); err != nil {
			t.Fatal(err)
		}
		if err := removeRetired(dir, operation, func(string) {}); err != nil {
			t.Fatal(err)
		}
	}
	for name, kept := range map[string]bool{stoppedKid + "-key.pem": false, stoppedKid + ".pem": false, "partner-key.pem": true, "partner.pem": true, "issuer.pem": true} {
		_, err := os.Stat(filepath.Join(dir, name))
		if exists := !errors.Is(err, os.ErrNotExist); exists != kept {
			t.Errorf("%s exists %v, want %v", name, exists, kept)
		}
	}
}

func TestReusedDeploymentMatchesThisRun(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	fetch := netip.MustParseAddr("192.0.2.10")
	if err := os.WriteFile(filepath.Join(state, baselineFile), indented(deployedBaseline(resolved, fetch)), 0o600); err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), caFile)
	settings := map[string]any{"upstream": map[string]any{"tls_profiles": []tlsProfile{{ID: fetchProfile, CAFile: ca}}}}
	if err := os.WriteFile(filepath.Join(state, configFile), indented(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkReused(state, deployedBaseline(resolved, fetch), ca); err != nil {
		t.Fatalf("same run: %v", err)
	}
	var mismatch *upstreamMismatch
	if err := checkReused(state, deployedBaseline(resolved, netip.MustParseAddr("192.0.2.11")), ca); err == nil || !errors.As(err, &mismatch) || !slices.Contains(mismatch.now, deployedAddress(resolved.services[0].listen, netip.MustParseAddr("192.0.2.11"))) {
		t.Fatalf("another -fetch: %v", err)
	}
	if err := checkReused(state, deployedBaseline(resolved, fetch), filepath.Join(t.TempDir(), caFile)); err == nil || !errors.Is(err, errCertMismatch) {
		t.Fatalf("another certs folder: %v", err)
	}
}

func TestDefaultHomeIsADataFolder(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		cache, cacheErr := os.UserCacheDir()
		config, configErr := os.UserConfigDir()
		if cacheErr != nil || configErr != nil {
			t.Fatalf("user directories: %v %v", cacheErr, configErr)
		}
		want := map[string]string{"windows": cache, "darwin": config}[runtime.GOOS]
		if data, err := dataFolder(); err != nil || data != want {
			t.Fatalf("data folder %q, want %q: %v", data, want, err)
		}
		return
	}
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	if home, err := homeFolder(""); err != nil || home != filepath.Join(data, "EAT40005-demo") {
		t.Fatalf("home %q: %v", home, err)
	}
	t.Setenv("XDG_DATA_HOME", "relative")
	t.Setenv("HOME", data)
	if home, err := homeFolder(""); err != nil || home != filepath.Join(data, ".local", "share", "EAT40005-demo") {
		t.Fatalf("home with a relative XDG_DATA_HOME %q: %v", home, err)
	}
}

func TestIdentityRefusesBytesPastItsLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, configFile), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := identifyDemo(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := readIdentity(dir); err != nil {
		t.Fatalf("as setup wrote it: %v", err)
	}
	path := filepath.Join(dir, identityFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		content  []byte
		accepted bool
	}{
		{"exactly at the limit", append(bytes.Clone(data), bytes.Repeat([]byte(" "), maxRecord-len(data))...), true},
		{"one byte past the limit", append(bytes.Clone(data), bytes.Repeat([]byte(" "), maxRecord-len(data)+1)...), false},
		{"text within the limit", append(bytes.Clone(data), "trailing"...), false},
		{"text past the limit", append(append(bytes.Clone(data), bytes.Repeat([]byte(" "), maxRecord)...), "trailing"...), false},
	} {
		if err := os.WriteFile(path, tc.content, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readIdentity(dir); (err == nil) != tc.accepted {
			t.Errorf("%s: %v, want accepted %v", tc.name, err, tc.accepted)
		}
	}
}

func TestReusedDeploymentChecksEveryUpstream(t *testing.T) {
	t.Parallel()
	fetch := netip.MustParseAddr("192.0.2.10")
	ca := filepath.Join(t.TempDir(), caFile)
	reuse := func(stored []byte) error {
		state := t.TempDir()
		if err := os.WriteFile(filepath.Join(state, baselineFile), stored, 0o600); err != nil {
			t.Fatal(err)
		}
		settings := map[string]any{"upstream": map[string]any{"tls_profiles": []tlsProfile{{ID: fetchProfile, CAFile: ca}}}}
		if err := os.WriteFile(filepath.Join(state, configFile), indented(settings), 0o600); err != nil {
			t.Fatal(err)
		}
		return checkReused(state, deployedBaseline(resolved, fetch), ca)
	}
	var mismatch *upstreamMismatch
	moved := deployedBaseline(resolved, fetch)
	upstreams := mapSlice(moved, "upstreams")
	upstreams[len(upstreams)-1]["url"] = "https://192.0.2.99:9504"
	if err := reuse(indented(moved)); err == nil || !errors.As(err, &mismatch) || !slices.Contains(mismatch.before, "192.0.2.99:9504") {
		t.Fatalf("a later upstream on another host: %v", err)
	}
	ported := deployedBaseline(resolved, fetch)
	mapSlice(ported, "upstreams")[0]["url"] = "https://192.0.2.10:9599"
	if err := reuse(indented(ported)); err == nil || !errors.As(err, &mismatch) || !slices.Contains(mismatch.before, "192.0.2.10:9599") {
		t.Fatalf("an upstream moved to another port alone: %v", err)
	}
	if err := reuse([]byte("not a policy")); err == nil || !errors.Is(err, errUnreadableBaseline) {
		t.Fatalf("an unreadable stored baseline: %v", err)
	}
}

func TestDemoRefusesALinkOfAnyName(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	outside := t.TempDir()
	target := filepath.Join(outside, "target")
	if err := os.WriteFile(target, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(outside, "folder")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{baselineFile, denyAllFile, auditFile, "gateway.previous.log", "k1.pem", "archive"} {
		link := filepath.Join(dir, name)
		aim := target
		if name == "archive" {
			aim = folder
		}
		if err := os.Symlink(aim, link); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("os.Symlink: %v", err)
			}
			t.Fatal(err)
		}
		var linked *linkedEntry
		if err := checkDemo(dir); err == nil || !errors.As(err, &linked) || linked.name != name {
			t.Errorf("%s: %v", name, err)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
	// A folder named archive holds the gateway's archived records; it is not a link.
	if err := os.Mkdir(filepath.Join(dir, "archive"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := checkDemo(dir); err != nil {
		t.Fatalf("a folder archive: %v", err)
	}
}
