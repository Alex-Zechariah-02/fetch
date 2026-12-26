// The next key command finishes a rotation only with the pair that it made,
// deletes the temporary key files that the marker proves, and never deletes
// the key that Accounts signs with.

package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// unfinishedRotation rotates dir's key up to the settings: the reload fails.
func unfinishedRotation(t *testing.T, dir string, admin *adminClient) pending {
	t.Helper()
	if _, err := changeKeys(dir, admin, "rotate", ""); !errors.Is(err, errReloadUnconfirmed) {
		t.Fatalf("a rotation without a reload: %v", err)
	}
	var operation pending
	if err := decodeRecord(filepath.Join(dir, pendingFile), &operation); err != nil {
		t.Fatal(err)
	}
	return operation
}

func TestFinishRefusesALostPair(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		public  bool // the public file is lost, not the private one
		content string
		earlier bool // a marker of an earlier version, without digests
		refused bool
	}{
		"private missing":          {refused: true},
		"private replaced":         {content: "foreign", refused: true},
		"public missing":           {public: true, refused: true},
		"public replaced":          {public: true, content: "foreign", refused: true},
		"earlier marker, missing":  {earlier: true, refused: true},
		"earlier marker, replaced": {earlier: true, content: "foreign"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := operatorTestState(t)
			var status atomic.Int32
			status.Store(http.StatusInternalServerError)
			admin := reloads(t, &status)
			operation := unfinishedRotation(t, dir, admin)
			if test.earlier {
				operation.PrivateDigest, operation.PublicDigest = "", ""
				if err := os.WriteFile(filepath.Join(dir, pendingFile), indented(operation), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			lost, public := pairFiles(dir, operation.Kid)
			if test.public {
				lost = public
			}
			original, err := os.ReadFile(lost)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(lost); err != nil {
				t.Fatal(err)
			}
			if test.content != "" {
				if err := os.WriteFile(lost, []byte(test.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			status.Store(http.StatusOK)
			_, err = changeKeys(dir, admin, "rotate", "")
			if !test.refused {
				if !errors.Is(err, errRecovery) {
					t.Fatalf("the command after the interruption: %v", err)
				}
				return
			}
			var refused *lostPair
			if !errors.As(err, &refused) || refused.path != lost || refused.kid != operation.Kid || refused.dir != dir {
				t.Fatalf("finishing without %s: %v", lost, err)
			}
			if kid := signingKid(t, dir); kid != "active" {
				t.Errorf("Accounts signs with %q after the refusal", kid)
			}
			// The first way on: the file comes back.
			if err := os.WriteFile(lost, original, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := changeKeys(dir, admin, "rotate", ""); !errors.Is(err, errRecovery) || signingKid(t, dir) != operation.Kid {
				t.Errorf("finishing with the file back: %v", err)
			}
		})
	}
}

func TestLostPairLeavesByRebind(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	before, err := os.ReadFile(filepath.Join(dir, configFile))
	if err != nil {
		t.Fatal(err)
	}
	var status atomic.Int32
	status.Store(http.StatusInternalServerError)
	admin := reloads(t, &status)
	operation := unfinishedRotation(t, dir, admin)
	private, public := pairFiles(dir, operation.Kid)
	// The second way on: the operator takes the key out of the settings and rebinds.
	if err := errors.Join(os.Remove(private), os.WriteFile(filepath.Join(dir, configFile), before, 0o600), identifyDemo(dir)); err != nil {
		t.Fatal(err)
	}
	status.Store(http.StatusOK)
	kid, err := changeKeys(dir, admin, "rotate", "")
	if err != nil || signingKid(t, dir) != kid {
		t.Fatalf("a rotation after the rebind: %v", err)
	}
	if _, err := os.Stat(public); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the public file of the lost pair: %v", err)
	}
}

func TestNextCommandClearsTemporaryKeys(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	operation, _ := stoppedRotation(t, dir, stoppedKid)
	files := map[string]string{".new-1.tmp": "private", ".new-2.tmp": "public", ".new-3.tmp": "torn", ".new-x.tmp": "private"}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := changeKeys(dir, newAdminClient(), "retire", "unknown"); !errors.Is(err, errUnknownKey) {
		t.Fatalf("the command after a stopped rotation: %v", err)
	}
	for name, kept := range map[string]bool{".new-1.tmp": false, ".new-2.tmp": false, ".new-3.tmp": true, ".new-x.tmp": true} {
		if found, err := present(filepath.Join(dir, name)); err != nil || found != kept {
			t.Errorf("%s is there: %t (%v), want %t", name, found, err, kept)
		}
	}
	// Named by every later command, with the marker gone.
	var said strings.Builder
	if err := clearTemporary(dir, pending{}, func(line string) { said.WriteString(line) }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(said.String(), "kept "+filepath.Join(dir, ".new-3.tmp")) || strings.Contains(said.String(), ".new-x.tmp") {
		t.Errorf("the operator is told %q (marker %s)", said.String(), operation.Kid)
	}
}

func TestDiscardKeepsTheSigningKey(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	operation, pair := stoppedRotation(t, dir, stoppedKid)
	// Accounts switched, then the operator restored the settings and rebound them.
	if err := os.WriteFile(filepath.Join(dir, signingFile), signingSettings(stoppedKid, operation.Private), 0o600); err != nil {
		t.Fatal(err)
	}
	var said strings.Builder
	if err := discardPending(dir, operation, func(line string) { said.WriteString(line) }); err != nil {
		t.Fatal(err)
	}
	for _, path := range pair {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("the key that Accounts signs with: %v", err)
		}
	}
	if !strings.Contains(said.String(), "demo keys rotate -dir "+dir) {
		t.Errorf("the operator is told %q", said.String())
	}
}

func TestSpecialKeyFileNamesTheWayOn(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	_, pair := stoppedRotation(t, dir, stoppedKid)
	if err := errors.Join(os.Remove(pair[0]), os.Mkdir(pair[0], 0o700)); err != nil {
		t.Fatal(err)
	}
	_, err := changeKeys(dir, newAdminClient(), "retire", "unknown")
	var blocked *blockedFile
	if !errors.As(err, &blocked) || blocked.path != pair[0] {
		t.Fatalf("a folder at a key name: %v", err)
	}
	if err := os.Rename(pair[0], filepath.Join(t.TempDir(), "away")); err != nil {
		t.Fatal(err)
	}
	if _, err := changeKeys(dir, newAdminClient(), "retire", "unknown"); !errors.Is(err, errUnknownKey) {
		t.Errorf("the command after the folder went away: %v", err)
	}
}
