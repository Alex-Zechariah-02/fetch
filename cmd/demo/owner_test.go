// A start changes nothing beside a folder that is not this launcher's, and
// still settles every folder that its own crash can leave.

package main

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

// foreign makes a folder of another program.
func foreign(t *testing.T, dir string) {
	t.Helper()
	plant(t, dir, "notes.txt", configFile)
}

// plant writes each of names, folders included, into dir.
func plant(t *testing.T, dir string, names ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(name), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
}

// contents is every path below home with its content, the operator lock included.
func contents(t *testing.T, home string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(home, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			found[path] = ""
			return err
		}
		data, err := os.ReadFile(path)
		found[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// earlierAt puts this launcher's earlier deployment of state aside.
func earlierAt(t *testing.T, state string) {
	t.Helper()
	moved(t, state, earlierState(state), "earlier")
}

func TestStartRefusesForeignFolders(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		make  func(t *testing.T, state string)
		named func(state string) string
	}{
		{"every folder", func(t *testing.T, state string) {
			foreign(t, state)
			foreign(t, earlierState(state))
			foreign(t, failedState(state))
		}, earlierState},
		{"the waiting folder alone", func(t *testing.T, state string) { foreign(t, earlierState(state)) }, earlierState},
		{"a waiting deployment of another state", func(t *testing.T, state string) {
			deployed(t, earlierState(state), "other")
		}, earlierState},
		{"a waiting deployment without its identity", func(t *testing.T, state string) {
			earlierAt(t, state)
			if err := os.Remove(filepath.Join(earlierState(state), identityFile)); err != nil {
				t.Fatal(err)
			}
		}, earlierState},
		{"the state", func(t *testing.T, state string) {
			earlierAt(t, state)
			foreign(t, state)
		}, func(state string) string { return state }},
		{"a state of another folder", func(t *testing.T, state string) {
			earlierAt(t, state)
			moved(t, state+"-other", state, "other")
		}, func(state string) string { return state }},
		{"a marked state without an identity", func(t *testing.T, state string) {
			earlierAt(t, state)
			plant(t, state, configFile, confirmedFile)
		}, func(state string) string { return state }},
		{"the state beside a leftover", func(t *testing.T, state string) {
			moved(t, state, deletedFolder(earlierState(state)), "left")
			foreign(t, state)
		}, func(state string) string { return state }},
		{"the failed folder", func(t *testing.T, state string) {
			earlierAt(t, state)
			deployed(t, state, "new")
			foreign(t, failedState(state))
		}, failedState},
		{"a failed deployment of another state", func(t *testing.T, state string) {
			earlierAt(t, state)
			deployed(t, state, "new")
			deployed(t, failedState(state), "other")
		}, failedState},
		{"a leftover", func(t *testing.T, state string) {
			deployed(t, state, "new")
			foreign(t, deletedFolder(state))
		}, deletedFolder},
		{"a leftover beside a replacement", func(t *testing.T, state string) {
			earlierAt(t, state)
			foreign(t, deletedFolder(earlierState(state)))
		}, func(state string) string { return deletedFolder(earlierState(state)) }},
		{"a leftover with a foreign archived file", func(t *testing.T, state string) {
			plant(t, deletedFolder(state), configFile, filepath.Join("archive", "photo.jpg"))
		}, deletedFolder},
		{"a leftover with a foreign temporary file in the gateway's archive", func(t *testing.T, state string) {
			plant(t, deletedFolder(state), configFile, filepath.Join("archive", ".apiward-archive.1photo.tmp"))
		}, deletedFolder},
		{"a leftover with a foreign temporary file in an API's archive", func(t *testing.T, state string) {
			plant(t, deletedFolder(state), configFile, filepath.Join("orders", "archive", ".fetch-archive.1photo.tmp"))
		}, deletedFolder},
	} {
		for _, fresh := range []bool{false, true} {
			name := test.name
			if fresh {
				name += " with -fresh"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				home := t.TempDir()
				state := filepath.Join(home, "state")
				test.make(t, state)
				before := contents(t, home)
				err := (gatewayHost{state: state}).up(t.TempDir(), fresh, false)
				var refused *foreignFolder
				if !errors.As(err, &refused) || refused.dir != test.named(state) {
					t.Errorf("up returned %v, want %s refused", err, test.named(state))
				}
				if after := contents(t, home); !maps.Equal(before, after) {
					t.Errorf("up left %v, want %v", after, before)
				}
			})
		}
	}
}

func TestSetAsideLeavesAForeignStateAlone(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	state := filepath.Join(home, "state")
	foreign(t, state)
	before := contents(t, home)
	if err := setAside(state); !errors.Is(err, errHalfMade) {
		t.Errorf("setAside returned %v, want %v", err, errHalfMade)
	}
	if after := contents(t, home); !maps.Equal(before, after) {
		t.Errorf("setAside left %v, want %v", after, before)
	}
}

func TestSettleTakesWhatACrashLeft(t *testing.T) {
	t.Parallel()
	// What a creation and its install write before the identity.
	half := []string{configFile, privateKeyFile, secretFile, baselineFile, databaseFile, databaseFile + "-wal", databaseFile + ".lock", auditFile, ".fetch-replace-1"}
	for _, test := range []struct {
		name   string
		make   func(t *testing.T, state string)
		failed bool // a folder of a failed deployment stays
	}{
		{"an empty state", func(t *testing.T, state string) { plant(t, state) }, true},
		{"a half-made state", func(t *testing.T, state string) { plant(t, state, half...) }, true},
		{"a half-made state and a half-made failed folder", func(t *testing.T, state string) {
			plant(t, state, half...)
			plant(t, failedState(state), half...)
		}, true},
		{"a failed folder whose deletion lost its settings", func(t *testing.T, state string) {
			moved(t, state, failedState(state), "older")
			if err := os.Remove(filepath.Join(failedState(state), configFile)); err != nil {
				t.Fatal(err)
			}
			deployed(t, state, "new")
		}, true},
		{"a leftover that lost its settings", func(t *testing.T, state string) {
			left := deletedFolder(earlierState(state))
			moved(t, state, left, "older")
			if err := os.Remove(filepath.Join(left, configFile)); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a leftover that lost its identity", func(t *testing.T, state string) {
			plant(t, deletedFolder(state), legacySecret, "orders.key", "orders.log", "gateway.previous.log", "fetch-20261224T000000-01234567.pem",
				filepath.Join("archive", "audit-20261224T000000.000000000.log.gz"))
		}, false},
		{"a leftover whose log archives a crash left half adopted", func(t *testing.T, state string) {
			plant(t, deletedFolder(state), "audit.log.archive", "audit.log.archive.tmp",
				filepath.Join("archive", ".apiward-archive"), filepath.Join("archive", ".apiward-archive.1234567890.tmp"),
				filepath.Join("orders", "orders-security.archive"), filepath.Join("orders", "orders-security.archive.tmp"), filepath.Join("orders", ".blocked.json.new"),
				filepath.Join("orders", "archive", ".fetch-archive"), filepath.Join("orders", "archive", ".fetch-archive.1234567890.tmp"),
				filepath.Join("orders", "archive", ".orders-security.log.probe"), filepath.Join("orders", "archive", ".probe.1234567890.tmp"))
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			state := filepath.Join(t.TempDir(), "state")
			earlierAt(t, state)
			test.make(t, state)
			if err := settle(state, func(string) {}); err != nil {
				t.Fatalf("settling returned %v", err)
			}
			holds(t, state, "earlier")
			holds(t, earlierState(state), "")
			holds(t, deletedFolder(state), "")
			holds(t, deletedFolder(earlierState(state)), "")
			if found, err := present(failedState(state)); err != nil || found != test.failed {
				t.Errorf("a failed folder is there: %t (%v), want %t", found, err, test.failed)
			}
		})
	}
}

func TestStartNamesNoForeignFailedDeployment(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "state")
	deployed(t, state, "new")
	foreign(t, failedState(state))
	var out strings.Builder
	if err := settle(state, func(line string) { out.WriteString(line) }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), failedState(state)+" "+errForeignState.Error()) || strings.Contains(out.String(), "delete it") {
		t.Errorf("settling printed %q, want %s named as foreign", out.String(), failedState(state))
	}
}

func TestChangedSettingsBesideAReplacementNameRebind(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "state")
	earlierAt(t, state)
	deployed(t, state, "new")
	if err := errors.Join(markConfirmed(state), os.WriteFile(filepath.Join(state, configFile), []byte("{ }"), 0o600)); err != nil {
		t.Fatal(err)
	}
	err := settle(state, func(string) {})
	var changed *rebindable
	if !errors.As(err, &changed) || changed.dir != state || !errors.Is(err, errConfigChanged) {
		t.Errorf("settling returned %v, want demo rebind named for %s", err, state)
	}
	holds(t, state, "new")
	holds(t, earlierState(state), "earlier")
}

func TestPrepareFolderRefusesForeignSiblings(t *testing.T) {
	// Serial: a process that a parallel test forks holds a closed lock until its exec.
	files := map[string][]byte{secretFile: []byte("secret"), signingFile: []byte("signing")}
	for _, sibling := range []func(string) string{asideFolder, stagedFolder} {
		for _, exists := range []bool{false, true} {
			dir := filepath.Join(t.TempDir(), "run")
			if exists {
				plant(t, dir, secretFile, signingFile)
			}
			foreign(t, sibling(dir))
			before := contents(t, filepath.Dir(dir))
			err := prepareOnce(dir, files)
			var refused *foreignFolder
			if !errors.As(err, &refused) || refused.dir != sibling(dir) {
				t.Errorf("a run beside a foreign %s returned %v, want it refused", sibling(dir), err)
			}
			after := contents(t, filepath.Dir(dir))
			delete(after, filepath.Join(filepath.Dir(dir), ".run.lock"))
			if !maps.Equal(before, after) {
				t.Errorf("a refused run left %v, want %v", after, before)
			}
		}
	}
}

func TestPrepareFolderClearsWhatACrashLeft(t *testing.T) {
	// Serial: a process that a parallel test forks holds a closed lock until its exec.
	files := map[string][]byte{secretFile: []byte("secret"), signingFile: []byte("signing")}
	dir := filepath.Join(t.TempDir(), "run")
	plant(t, dir, secretFile, signingFile)
	plant(t, asideFolder(dir), "orders.key", "orders.log", filepath.Join("orders", guard.LogFile("orders")), filepath.Join("orders", guard.KeysFile))
	plant(t, stagedFolder(dir), secretFile, guard.BlockedFile)
	if err := prepareOnce(dir, files); err != nil {
		t.Fatal(err)
	}
	for _, left := range []string{asideFolder(dir), stagedFolder(dir)} {
		if found, err := present(left); err != nil || found {
			t.Errorf("%s is there: %t (%v), want it gone", left, found, err)
		}
	}
	if secret, err := os.ReadFile(filepath.Join(dir, secretFile)); err != nil || string(secret) != "secret" {
		t.Errorf("the run's secret changed (%v)", err)
	}
}
