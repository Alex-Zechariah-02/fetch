// A SIGTERM on Linux while a command creates a deployment: demo up and demo
// setup end the creation in order instead of dying with a half-made folder.

package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSignalEndsTheCreationOfUp(t *testing.T) {
	// Serial: the signal reaches the whole process.
	apiward := t.TempDir()
	if err := os.MkdirAll(filepath.Join(apiward, "cmd", "apiward"), 0o700); err != nil {
		t.Fatal(err)
	}
	creating := make(chan struct{})
	password := strings.Repeat("a", minPassword) + "\n"
	host := gatewayHost{
		state: filepath.Join(t.TempDir(), "state"),
		input: bufio.NewReader(strings.NewReader(password + password)),
		build: func(sources) (builtPrograms, error) { return builtPrograms{}, nil },
		create: func(ctx context.Context, _ builtPrograms, _ io.Writer) error {
			close(creating)
			<-ctx.Done()
			return errCreateStopped
		},
	}
	result := make(chan error, 1)
	go func() { result <- host.up(apiward, false, false) }()
	select {
	case <-creating:
	case err := <-result:
		t.Fatalf("up returned %v before the creation", err)
	case <-time.After(promptBound):
		t.Fatal("up never created the deployment")
	}
	terminate(t)
	if err := ended(t, result); !errors.Is(err, errCreateStopped) {
		t.Fatalf("a stop during the creation returned %v, want %v", err, errCreateStopped)
	}
}

func TestSignalEndsSetup(t *testing.T) {
	// Serial: setup prints to the process's standard output, and the signal reaches the whole process.
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	for _, page := range []string{adminFolder, "demo"} {
		if err := os.MkdirAll(filepath.Join(parent, page), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, page, "index.html"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	output, printed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { output.Close() })
	stdout := os.Stdout
	os.Stdout = printed
	t.Cleanup(func() {
		os.Stdout = stdout
		printed.Close()
	})
	if err := output.SetReadDeadline(time.Now().Add(promptBound)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "state")
	result := make(chan error, 1)
	go func() { result <- setup([]string{"-dir", dir, "-web", parent, "-gateway", binary}) }()
	if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != installWaits+"\n" {
		t.Fatalf("the installer printed %q (%v)", line, err)
	}
	terminate(t)
	if err := ended(t, result); !errors.Is(err, errCreateStopped) {
		t.Fatalf("a stopped setup returned %v, want %v", err, errCreateStopped)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a stopped setup left its folder: %v", err)
	}
}
