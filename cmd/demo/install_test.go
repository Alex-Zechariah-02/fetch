// The creation of a deployment that ends early: a stop interrupts the
// gateway's install and leaves no folder, and a folder that a crash left half
// made is refused with the way on.

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// What the stand-in installer prints once it waits and once it was interrupted.
const (
	installWaits = "waiting"
	installEnds  = "interrupted"
)

// standInstall is an install that never finishes by itself: it ends on an
// interrupt, or after promptBound when the launcher never sends one.
func standInstall() {
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	fmt.Println(installWaits)
	select {
	case <-interrupts:
		fmt.Println(installEnds)
	case <-time.After(promptBound):
	}
	os.Exit(1)
}

// installOutput keeps an install's output; begun closes at its first write.
type installOutput struct {
	text  bytes.Buffer
	begun chan struct{}
	once  sync.Once
}

func (o *installOutput) Write(p []byte) (int, error) {
	defer o.once.Do(func() { close(o.begun) })
	return o.text.Write(p)
}

func TestStopDuringTheInstallRemovesTheFolder(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "state")
	files, err := serviceFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	files[configFile] = []byte("{}\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := &installOutput{begun: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- createState(ctx, dir, files, baselinePolicy(resolved), binary, out) }()
	select {
	case <-out.begun:
	case err := <-result:
		t.Fatalf("the creation returned %v before its install ran", err)
	case <-time.After(promptBound):
		t.Fatal("the install never ran")
	}
	// A crash now leaves this folder: the next start must not take it for a deployment.
	if _, err := (gatewayHost{state: dir}).inspect(); !errors.Is(err, errHalfMade) {
		t.Errorf("a folder whose install still runs: %v, want %v", err, errHalfMade)
	}
	cancel()
	if err := ended(t, result); !errors.Is(err, errCreateStopped) {
		t.Fatalf("a stopped creation returned %v, want %v", err, errCreateStopped)
	}
	// An installer that was killed instead could not have closed its database.
	if !strings.Contains(out.text.String(), installEnds) {
		t.Errorf("the installer was not interrupted; it printed %q", out.text.String())
	}
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a stopped creation left its folder: %v", err)
	}
}

func TestHalfMadeFolderNamesTheWayOn(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(state, privateKeyFile)
	if err := os.WriteFile(key, []byte("half made"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, start := range map[string]func() error{
		"up": func() error {
			_, err := gatewayHost{state: state}.inspect()
			return err
		},
		"up -fresh": func() error { return setAside(state) },
		"setup": func() error {
			return createState(t.Context(), state, map[string][]byte{}, baselinePolicy(resolved), "", nil)
		},
	} {
		if err := start(); !errors.Is(err, errHalfMade) {
			t.Errorf("%s on a half-made folder: %v, want %v", name, err, errHalfMade)
		}
	}
	if _, err := os.Lstat(key); err != nil {
		t.Errorf("a refused start changed the folder: %v", err)
	}
}
