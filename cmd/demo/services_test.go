// The service start arguments of each protection mode and the refusal of a
// mode whose gateway key file does not match it.

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestServicesStartWithTheirChecks(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		checks  hostChecks
		keySet  bool
		gateway bool
		local   bool
	}{
		{"gateway checks", gatewayChecks, true, true, false},
		{"built-in checks", builtinChecks, false, false, true},
		{"no checks", noChecks, false, false, false},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			access := apiAccess{checks: test.checks}
			if test.keySet {
				access.keySet = filepath.Join(dir, assertionSetFile)
			}
			c := newChildren(dir)
			addresses, err := c.startServices(dir, binary, binary, nil, access)
			defer joinServices(t, c)
			if err != nil {
				t.Fatal(err)
			}
			if len(addresses) != 2*len(resolved.services) || len(c.processes) != len(resolved.services) {
				t.Fatalf("started %d services with %d addresses, want %d each", len(c.processes), len(addresses)/2, len(resolved.services))
			}
			for i, process := range c.processes {
				args := process.Args
				value, present := argument(args, "-gateway-key")
				if present != test.gateway || (test.gateway && value != access.keySet) {
					t.Errorf("%s gateway key = %q, %v; want %q", c.names[i], value, present, access.keySet)
				}
				value, present = argument(args, "-local-security")
				wantLocal := filepath.Join(dir, c.names[i])
				if present != test.local || (test.local && value != wantLocal) {
					t.Errorf("%s local security = %q, %v; want %q", c.names[i], value, present, wantLocal)
				}
				proxy, present := argument(args, "-local-security-trusted-proxy")
				if present != test.local || (test.local && proxy != localProxyAddress) {
					t.Errorf("%s trusted proxy = %q, %v; want %q", c.names[i], proxy, present, localProxyAddress)
				}
			}
		})
	}

	for _, test := range []struct {
		name   string
		access apiAccess
	}{
		{"gateway checks without a key file", apiAccess{checks: gatewayChecks}},
		{"no checks with a key file", apiAccess{checks: noChecks, keySet: "keys.json"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			c := newChildren(dir)
			addresses, err := c.startServices(dir, binary, binary, nil, test.access)
			if !errors.Is(err, errAccess) {
				t.Fatalf("startServices returned %v, want %v", err, errAccess)
			}
			if len(addresses) != 0 || len(c.processes) != 0 {
				t.Errorf("started %d services with %d addresses, want none", len(c.processes), len(addresses))
			}
			for _, name := range keyFiles() {
				if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s exists or could not be checked: %v", name, err)
				}
			}
		})
	}
}

// argument is the value after flag in args; a trailing flag has an empty value.
func argument(args []string, flag string) (string, bool) {
	at := slices.Index(args, flag)
	if at < 0 {
		return "", false
	}
	if at+1 == len(args) {
		return "", true
	}
	return args[at+1], true
}

// joinServices drains the test binaries' exits and joins their reapers; the
// exits are expected because the test binary refuses the services' flags.
func joinServices(t *testing.T, c *children) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for range c.processes {
		select {
		case <-c.exited:
		case <-deadline:
			t.Fatal("a service child never exited")
		}
	}
	c.reapers.Wait()
}
