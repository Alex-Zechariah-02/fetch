// The internal call keys a run writes: one new key per calling service,
// named as the services read them, replaced on each run; stop's report of
// the children whose exit no watcher received; and stop letting an
// interrupted child exit by itself, the real service programs included.
// A start past the fixed child count is refused before its log opens.

package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

func TestNewKeysServeEachService(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := newKeys(dir); err != nil {
		t.Fatal(err)
	}
	first := map[string][]byte{}
	for _, name := range keyFiles() {
		key, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		first[name] = key
	}
	if err := newKeys(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"inventory", "orders", "reports", "support"} {
		keys, err := services.ReadKeys(dir, name)
		if err != nil || len(keys) == 0 {
			t.Fatalf("%s keys: %v", name, err)
		}
	}
	for _, name := range keyFiles() {
		again, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || bytes.Equal(first[name], again) {
			t.Errorf("a new run kept the old %s: %v", name, err)
		}
	}
}

func TestStopReportsOnlyUnreceivedExits(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := newChildren(t.TempDir())
	// An unknown test flag makes the test binary exit 2 at once.
	if _, err := c.start("first", binary, "-test.unknown"); err != nil {
		t.Fatal(err)
	}
	reported := <-c.exited
	if _, err := c.start("second", binary, "-test.unknown"); err != nil {
		t.Fatal(err)
	}
	err = c.stop()
	var names []string
	for _, failure := range failures[stopError](err) {
		names = append(names, failure.name)
	}
	if !slices.Equal(names, []string{"second"}) || errors.Is(err, errShutdown) {
		t.Fatalf("stop after %s was reported: %v", reported.name, err)
	}
}

// failures are the errors of type T among the errors joined in err.
func failures[T error](err error) []T {
	switch e := any(err).(type) {
	case T:
		return []T{e}
	case interface{ Unwrap() []error }:
		var found []T
		for _, joined := range e.Unwrap() {
			found = append(found, failures[T](joined)...)
		}
		return found
	}
	return nil
}

// The built services and accounts programs stop cleanly on demo run's
// interrupt: stop reports a child that the signal killed.
func TestServiceProgramsStopOnAnInterrupt(t *testing.T) {
	t.Parallel()
	fetch, err := fetchRepository()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	services, accounts, err := buildServices(fetch, filepath.Join(dir, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := serviceFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := newKeys(dir); err != nil {
		t.Fatal(err)
	}
	// Only this test binds 127.0.0.5, so its released ports stay free for the children.
	var addresses []string
	var held []net.Listener
	for range 4 {
		listener, err := net.Listen("tcp", "127.0.0.5:0")
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, listener)
		addresses = append(addresses, listener.Addr().String())
	}
	for _, listener := range held {
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(dir, secretFile)
	c := newChildren(dir)
	_, inventoryErr := c.start("inventory", services, "-service", "inventory", "-listen", addresses[0], "-control", addresses[1], "-control-secret", secret, "-keys", dir)
	_, accountsErr := c.start("accounts", accounts, "-listen", addresses[2], "-control", addresses[3], "-control-secret", secret, "-signing-settings", filepath.Join(dir, signingFile))
	startErr := errors.Join(inventoryErr, accountsErr)
	if startErr == nil {
		startErr = c.awaitListening(t.Context(), addresses, time.Now().Add(30*time.Second))
	}
	stopErr := c.stop()
	if startErr != nil {
		t.Fatal(startErr)
	}
	if stopErr != nil {
		t.Fatalf("stop: %v", stopErr)
	}
}

func TestStartRefusesAChildWithoutASlot(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	c := newChildren(dir)
	c.exited = make(chan processExit, 1)
	if _, err := c.start("first", binary, "-test.run=^$"); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-c.exited:
		if result.err != nil {
			t.Fatalf("the first child exited with %v", result.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the first child never exited")
	}
	_, startErr := c.start("second", binary, "-test.run=^$")
	stopped := make(chan error, 1)
	go func() { stopped <- c.stop() }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop after the refused start: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("stop did not return within 30 seconds")
	}
	if !errors.Is(startErr, errChildLimit) {
		t.Fatalf("the second start returned %v, want %v", startErr, errChildLimit)
	}
	if _, err := os.Stat(filepath.Join(dir, "second.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused child's log exists or could not be checked: %v", err)
	}
}

// TestChildAwaitsInterrupt is the child of TestStopLetsAnInterruptedChildExit
// when run with the argument await-interrupt; otherwise it does nothing. It
// acknowledges the interrupt on its control connection and exits cleanly
// only when the parent releases it there.
func TestChildAwaitsInterrupt(t *testing.T) {
	if flag.Arg(0) != "await-interrupt" {
		return
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	connection, err := net.Dial("tcp", flag.Arg(1))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	// Bounds a lost parent: the child fails instead of waiting forever.
	if err := connection.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Write([]byte("ready\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-interrupts:
	case <-time.After(30 * time.Second):
		t.Fatal("no interrupt arrived")
	}
	if _, err := connection.Write([]byte("interrupted\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(connection); err != nil {
		t.Fatalf("no release: %v", err)
	}
}

// TestStopLetsAnInterruptedChildExit fails when stop kills a child it
// interrupted: the child stays alive after the interrupt until released,
// so a kill that stop sends lands before the release.
func TestStopLetsAnInterruptedChildExit(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	c := newChildren(dir)
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	childLog := func() string {
		output, err := os.ReadFile(filepath.Join(dir, "waiter.log"))
		if err != nil {
			return err.Error()
		}
		return string(output)
	}
	if _, err := c.start("waiter", binary, "-test.run=^TestChildAwaitsInterrupt$", "--", "await-interrupt", listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	// The child's control connection; a child that never dials ends the test at its deadline.
	if err := listener.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	connection, err := listener.AcceptTCP()
	if err != nil {
		t.Fatalf("the child never connected (%v): %q", err, childLog())
	}
	defer connection.Close()
	if err := connection.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(connection)
	expect := func(want string) {
		t.Helper()
		line, err := lines.ReadString('\n')
		if err != nil || line != want+"\n" {
			t.Fatalf("child said %q (%v), want %q; log %q", line, err, want, childLog())
		}
	}
	expect("ready")
	stopped := make(chan error, 1)
	go func() { stopped <- c.stop() }()
	expect("interrupted")
	// Release: the child exits cleanly now unless stop also killed it.
	if err := connection.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop after a clean interrupt: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("stop did not return after the child's release")
	}
}
