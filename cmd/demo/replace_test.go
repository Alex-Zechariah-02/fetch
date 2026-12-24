// A start with -fresh that ends early gives the earlier deployment back, one
// that completes deletes it, and the next start settles what a crash left.

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// deployed makes an identified deployment whose audit log holds text.
func deployed(t *testing.T, state, text string) {
	t.Helper()
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		configFile:   []byte("{}"),
		auditFile:    []byte(text),
		baselineFile: indented(baselinePolicy(resolved)),
		denyAllFile:  indented(denyAll(baselinePolicy(resolved))),
	} {
		if err := os.WriteFile(filepath.Join(state, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := identifyDemo(state); err != nil {
		t.Fatal(err)
	}
}

// moved makes a deployment at state and moves it to dir, as the launcher does.
func moved(t *testing.T, state, dir, text string) {
	t.Helper()
	deployed(t, state, text)
	if err := os.Rename(state, dir); err != nil {
		t.Fatal(err)
	}
}

// holds fails unless dir's audit log is text; an empty text means no folder.
func holds(t *testing.T, dir, text string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, auditFile))
	if text == "" {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there: %v", dir, err)
		}
		return
	}
	if err != nil || string(got) != text {
		t.Errorf("%s holds the audit log %q (%v), want %q", dir, got, err, text)
	}
}

// checkout is a folder that up takes for an APIWard checkout.
func checkout(t *testing.T) string {
	t.Helper()
	apiward := t.TempDir()
	if err := os.MkdirAll(filepath.Join(apiward, "cmd", "apiward"), 0o700); err != nil {
		t.Fatal(err)
	}
	return apiward
}

// freshHost answers the password prompts and makes a new deployment in state,
// which run then runs.
func freshHost(t *testing.T, state string, run func(ctx context.Context, programs builtPrograms, ready func()) error) gatewayHost {
	t.Helper()
	password := strings.Repeat("a", minPassword) + "\n"
	return gatewayHost{
		state: state,
		input: bufio.NewReader(strings.NewReader(password + password)),
		build: func(sources) (builtPrograms, error) { return builtPrograms{}, nil },
		create: func(_ context.Context, _ builtPrograms, out io.Writer) error {
			deployed(t, state, "new")
			_, err := fmt.Fprintln(out, enrolmentLine+" valid: secret")
			return err
		},
		run: run,
	}
}

func TestFreshGivesTheEarlierStateBack(t *testing.T) {
	t.Parallel()
	failure := errors.New("the gateway exited")
	for _, test := range []struct {
		name    string
		created error // what the creation returns
		want    error
		failed  string // the audit log of the folder that keeps the new deployment
	}{
		{"stopped in the creation", errCreateStopped, errCreateStopped, ""},
		{"ended before an administrator", nil, failure, "new"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			state := filepath.Join(t.TempDir(), "state")
			if test.failed != "" {
				// An earlier start that failed too must not keep this one from going back.
				moved(t, state, failedState(state), "older")
			}
			deployed(t, state, "earlier")
			host := freshHost(t, state, func(context.Context, builtPrograms, func()) error { return failure })
			if test.created != nil {
				host.create = func(context.Context, builtPrograms, io.Writer) error { return test.created }
			}
			if err := host.up(checkout(t), true, false); !errors.Is(err, test.want) {
				t.Fatalf("up -fresh returned %v, want %v", err, test.want)
			}
			holds(t, state, "earlier")
			holds(t, failedState(state), test.failed)
			holds(t, earlierState(state), "")
			if err := checkDemo(state); err != nil {
				t.Errorf("the earlier deployment cannot run again: %v", err)
			}
		})
	}
}

func TestNextStartSettlesAnInterruptedReplacement(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		made, done bool   // the new folder exists, its baseline is confirmed
		want       string // the audit log of the deployment that stays
		failed     string
	}{
		{"before the new folder", false, false, "earlier", ""},
		{"before the new baseline", true, false, "earlier", "new"},
		{"after the new baseline", true, true, "new", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			state := filepath.Join(t.TempDir(), "state")
			deployed(t, state, "earlier")
			if err := setAside(state); err != nil {
				t.Fatal(err)
			}
			if test.made {
				deployed(t, state, "new")
			}
			if test.done {
				if err := markConfirmed(state); err != nil {
					t.Fatal(err)
				}
			}
			// The start ends right after the settling: no APIWard checkout is there.
			if err := (gatewayHost{state: state}).up(t.TempDir(), false, false); err == nil {
				t.Fatal("up started without an APIWard checkout")
			}
			holds(t, state, test.want)
			holds(t, failedState(state), test.failed)
			holds(t, earlierState(state), "")
		})
	}
}

func TestFreshDeletesTheEarlierStateOnceComplete(t *testing.T) {
	// Serial: setupAdmin replaces the process-wide Admin API address.
	calls := setupAdmin(t, "bootstrap_locked", http.StatusCreated)
	state := filepath.Join(t.TempDir(), "state")
	deployed(t, state, "earlier")
	failure := errors.New("the gateway exited")
	host := freshHost(t, state, func(ctx context.Context, _ builtPrograms, ready func()) error {
		ready()
		probe := time.NewTicker(10 * time.Millisecond)
		defer probe.Stop()
		bound := time.After(promptBound)
		for {
			if _, err := os.Lstat(earlierState(state)); errors.Is(err, os.ErrNotExist) {
				return failure
			}
			select {
			case <-probe.C:
			case <-ctx.Done():
				return errors.New("up ended the run before it deleted the earlier state")
			case <-bound:
				return errors.New("the earlier state stayed while the new deployment ran")
			}
		}
	})
	if err := host.up(checkout(t), true, false); !errors.Is(err, failure) {
		t.Fatalf("up -fresh returned %v, want %v", err, failure)
	}
	if calls.enrolled.Load() != 1 || calls.confirmed.Load() != 1 {
		t.Errorf("up sent %d enrolments and %d confirmations, want one each", calls.enrolled.Load(), calls.confirmed.Load())
	}
	holds(t, state, "new")
	holds(t, failedState(state), "")
}

func TestSettleFinishesAnInterruptedDeletion(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"state", ".state.earlier"} {
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			state := filepath.Join(home, "state")
			deployed(t, state, "new")
			left := filepath.Join(home, "."+base+".deleted")
			inner := filepath.Join(left, "archive")
			key := filepath.Join(inner, assertionKeyFile)
			if err := errors.Join(os.MkdirAll(inner, 0o700), os.WriteFile(key, []byte("key"), 0o600)); err != nil {
				t.Fatal(err)
			}
			// Windows keeps an open file, other systems a file in a folder without write permission.
			held, err := os.Open(key)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(inner, 0o500); err != nil {
				t.Fatal(err)
			}
			reason := os.RemoveAll(left)
			if reason == nil {
				t.Fatalf("%s could be deleted, want a folder that cannot go", left)
			}
			var kept strings.Builder
			if err := settle(state, func(line string) { kept.WriteString(line) }); err != nil {
				t.Errorf("settling beside a folder that cannot go: %v, want the start to go on", err)
			}
			for _, part := range []string{left, "private keys", reason.Error(), "next start tries again"} {
				if !strings.Contains(kept.String(), part) {
					t.Errorf("settling beside a folder that cannot go printed %q, want %q in it", kept.String(), part)
				}
			}
			holds(t, state, "new")
			if err := errors.Join(held.Close(), os.Chmod(inner, 0o700)); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			if err := settle(state, func(line string) { out.WriteString(line) }); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), left) {
				t.Errorf("settling printed %q, want the folder %s named", out.String(), left)
			}
			holds(t, left, "")
			holds(t, state, "new")
		})
	}
}

func TestEveryStartNamesAFailedDeployment(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "state")
	deployed(t, state, "earlier")
	if err := setAside(state); err != nil {
		t.Fatal(err)
	}
	// A crash between the two renames of the settling leaves these two folders.
	moved(t, state, failedState(state), "new")
	for _, start := range []string{"the first start", "the second start"} {
		var out strings.Builder
		if err := settle(state, func(line string) { out.WriteString(line) }); err != nil {
			t.Fatalf("%s: %v", start, err)
		}
		if !strings.Contains(out.String(), failedState(state)) || !strings.Contains(out.String(), "private keys") {
			t.Errorf("%s printed %q, want %s and its private keys named", start, out.String(), failedState(state))
		}
		holds(t, state, "earlier")
		holds(t, failedState(state), "new")
	}
}
