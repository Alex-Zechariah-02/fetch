// A rotation that never reached the gateway settings leaves no key pair: the
// next key command deletes the files that the marker proves, and keeps every
// other file and a pair that the settings name.

package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stoppedKid is a key ID of the form that keys rotate generates.
const stoppedKid = "fetch-20261224T010203-0a1b2c3d"

func TestNewKidHasTheCheckedForm(t *testing.T) {
	t.Parallel()
	for _, kid := range []string{newKid(), stoppedKid} {
		if !rotatedKid.MatchString(kid) {
			t.Errorf("the generated key ID %q is refused", kid)
		}
	}
}

// stoppedRotation writes what a rotation to kid leaves when it stops before
// the settings: the marker and the pair.
func stoppedRotation(t *testing.T, dir, kid string) (pending, []string) {
	t.Helper()
	private, public := pairFiles(dir, kid)
	operation := pending{
		Action: "rotate", Kid: kid, Private: private, Config: strings.Repeat("0", 64),
		PrivateDigest: hexDigest([]byte("private")), PublicDigest: hexDigest([]byte("public")),
	}
	marker := filepath.Join(dir, pendingFile)
	if err := errors.Join(
		os.WriteFile(marker, indented(operation), 0o600),
		os.WriteFile(private, []byte("private"), 0o600),
		os.WriteFile(public, []byte("public"), 0o600),
	); err != nil {
		t.Fatal(err)
	}
	return operation, []string{private, public}
}

func TestStoppedRotationLeavesNoPair(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	_, pair := stoppedRotation(t, dir, stoppedKid)
	if _, err := changeKeys(dir, newAdminClient(), "retire", "unknown"); !errors.Is(err, errUnknownKey) {
		t.Fatalf("the command after a stopped rotation: %v", err)
	}
	for _, path := range append(pair, filepath.Join(dir, pendingFile)) {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after a stopped rotation: %v", filepath.Base(path), err)
		}
	}
}

func TestStoppedRotationStaysWithAChangedSecret(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	stoppedRotation(t, dir, stoppedKid)
	if err := os.WriteFile(filepath.Join(dir, secretFile), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := contents(t, dir)
	if _, err := changeKeys(dir, newAdminClient(), "retire", "unknown"); !errors.Is(err, errSecretChanged) {
		t.Fatalf("recovery in a folder with a changed secret: %v", err)
	}
	after := contents(t, dir)
	delete(after, filepath.Join(dir, lockFile))
	if !maps.Equal(before, after) {
		t.Errorf("the refused recovery left %v, want %v", after, before)
	}
}

func TestStoppedRotationKeepsNamedPair(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	_, pair := stoppedRotation(t, dir, stoppedKid)
	// The settings name the key, as after a change by hand and a rebind.
	settings := strings.ReplaceAll(`{"gateway":{"jwt":{"keys":[{"kid":"KID","public_key_file":"KID.pem"}]}}}`, "KID", stoppedKid)
	if err := errors.Join(os.WriteFile(filepath.Join(dir, configFile), []byte(settings), 0o600), identifyDemo(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := changeKeys(dir, newAdminClient(), "retire", "unknown"); !errors.Is(err, errUnknownKey) {
		t.Fatalf("the command after a stopped rotation: %v", err)
	}
	for _, path := range pair {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("a key that the settings name: %v", err)
		}
	}
}

func TestStoppedRotationKeepsForeignFiles(t *testing.T) {
	t.Parallel()
	private, public := pairFiles("", stoppedKid)
	for name, test := range map[string]struct {
		made    map[string]string // the files beside the marker
		earlier bool              // a marker of an earlier version, without digests
		kept    []string
	}{
		"no files":                  {},
		"foreign private file":      {made: map[string]string{private: "foreign"}, kept: []string{private}},
		"foreign public file":       {made: map[string]string{private: "private", public: "foreign"}, kept: []string{public}},
		"both changed afterwards":   {made: map[string]string{private: "changed", public: "changed"}, kept: []string{private, public}},
		"marker of earlier version": {made: map[string]string{private: "private", public: "public"}, earlier: true, kept: []string{private, public}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := operatorTestState(t)
			operation, pair := stoppedRotation(t, dir, stoppedKid)
			for _, path := range pair {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if test.earlier {
				operation.PrivateDigest, operation.PublicDigest = "", ""
				if err := os.WriteFile(filepath.Join(dir, pendingFile), indented(operation), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for file, content := range test.made {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var said strings.Builder
			if err := discardPending(dir, operation, func(line string) { said.WriteString(line + "\n") }); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{}
			for _, file := range test.kept {
				want[filepath.Join(dir, file)] = test.made[file]
				if !strings.Contains(said.String(), "kept "+filepath.Join(dir, file)) {
					t.Errorf("the operator is not told that %s stays: %q", file, said.String())
				}
			}
			after := contents(t, dir)
			maps.DeleteFunc(after, func(path, _ string) bool { return !strings.HasSuffix(path, ".pem") })
			if !maps.Equal(after, want) {
				t.Errorf("key files after the recovery: %v, want %v", after, want)
			}
			if _, err := changeKeys(dir, newAdminClient(), "retire", "unknown"); !errors.Is(err, errUnknownKey) {
				t.Errorf("the next key command: %v", err)
			}
		})
	}
}

func TestRotationKeepsAnOccupiedDestination(t *testing.T) {
	t.Parallel()
	for occupied := range 2 {
		dir := operatorTestState(t)
		operation, pair := stoppedRotation(t, dir, stoppedKid)
		if err := errors.Join(os.Remove(pair[1-occupied]), os.WriteFile(pair[occupied], []byte("foreign"), 0o600)); err != nil {
			t.Fatal(err)
		}
		if err := writePair(dir, stoppedKid, []byte("private"), []byte("public")); !errors.Is(err, os.ErrExist) {
			t.Fatalf("a pair over an existing file: %v", err)
		}
		if err := discardPending(dir, operation, func(string) {}); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(pair[occupied]); err != nil || string(data) != "foreign" {
			t.Errorf("the file that was there holds %q (%v)", data, err)
		}
		if _, err := os.Stat(pair[1-occupied]); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the other file of the failed rotation: %v", err)
		}
	}
}

func TestPendingRotationOfAnotherFormIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ kid, private string }{
		{kid: "other"},
		{kid: stoppedKid + "0"},
		{kid: "../" + stoppedKid},
		{kid: stoppedKid, private: "elsewhere.pem"},
	} {
		dir := operatorTestState(t)
		operation, _ := stoppedRotation(t, dir, test.kid)
		if test.private != "" {
			operation.Private = filepath.Join(filepath.Dir(dir), test.private)
			if err := os.WriteFile(filepath.Join(dir, pendingFile), indented(operation), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// The folder above too: an ID can lead there.
		before := contents(t, filepath.Dir(dir))
		_, err := changeKeys(dir, newAdminClient(), "retire", "unknown")
		var refused *foreignRecord
		if !errors.As(err, &refused) || *refused != (foreignRecord{operation.Kid, operation.Private, dir}) {
			t.Errorf("a marker for %q with %q: %v", operation.Kid, operation.Private, err)
		}
		after := contents(t, filepath.Dir(dir))
		// The operator lock of the command.
		delete(after, filepath.Join(dir, lockFile))
		if !maps.Equal(before, after) {
			t.Errorf("the refused marker for %q changed the files", operation.Kid)
		}
	}
}
