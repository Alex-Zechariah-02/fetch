// The home locks of demo up: a run on a part whose lock another up holds
// is refused at the start, and a run on the free part meets only the
// refusal of its flags.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestUpRefusesALinkedLock(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Symlink(outside, filepath.Join(home, ".up-fetch.lock")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("os.Symlink: %v", err)
		}
		t.Fatal(err)
	}
	// The mode refuses -fresh, so the run ends without a build.
	if err := up([]string{"-home", home, "-standalone", "-fresh"}); !errors.Is(err, errHomeHeld) {
		t.Errorf("a linked lock: %v, want %q", err, errHomeHeld)
	}
	if _, err := os.Lstat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lock made a file outside the home folder: %v", err)
	}
}

func TestUpRefusesAHomeInUse(t *testing.T) {
	// Serial: a process that a parallel test forks holds a closed lock until its exec.
	home := t.TempDir()
	for _, tc := range []struct {
		name  string
		part  string
		args  []string // the last is one flag the mode refuses, so no case builds a program
		inUse bool
	}{
		{"one machine with the fetch lock held", "fetch", []string{"-measure"}, true},
		{"standalone with the fetch lock held", "fetch", []string{"-standalone", "-fresh"}, true},
		{"local with the fetch lock held", "fetch", []string{"-local", "-fresh"}, true},
		{"role fetch with the fetch lock held", "fetch", []string{"-role", "fetch", "-fresh"}, true},
		{"role gateway with the fetch lock held", "fetch", []string{"-role", "gateway", "-measure"}, false},
		{"one machine with the gateway lock held", "gateway", []string{"-measure"}, true},
		{"role gateway with the gateway lock held", "gateway", []string{"-role", "gateway", "-measure"}, true},
		{"role fetch with the gateway lock held", "gateway", []string{"-role", "fetch", "-fresh"}, false},
	} {
		func() {
			lock, err := lockEarlierDemo(filepath.Join(home, ".up-"+tc.part+".lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := lock.Close(); err != nil {
					t.Errorf("%s: releasing the held lock: %v", tc.name, err)
				}
			}()
			err = up(append([]string{"-home", home}, tc.args...))
			if tc.inUse {
				if !errors.Is(err, errHomeHeld) {
					t.Errorf("%s: %v, want %q", tc.name, err, errHomeHeld)
				}
			} else if flags, ok := errors.AsType[*extraFlagsError](err); !ok || !slices.Contains(flags.extra, tc.args[len(tc.args)-1]) {
				t.Errorf("%s: %v, want the refusal of %s", tc.name, err, tc.args[len(tc.args)-1])
			}
		}()
	}
	// A lock a finished run released no longer refuses.
	err := up([]string{"-home", home, "-measure"})
	if flags, ok := errors.AsType[*extraFlagsError](err); !ok || !slices.Contains(flags.extra, "-measure") {
		t.Fatalf("after the lock is closed, one machine: %v, want the refusal of -measure", err)
	}
}
