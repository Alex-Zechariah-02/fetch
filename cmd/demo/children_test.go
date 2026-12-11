// The internal call keys a run writes: one new key per calling service,
// named as the services read them, replaced on each run; stop's report of
// the children whose exit no watcher received; and stop letting an
// interrupted child exit by itself.

package main

import (
	"bytes"
	"errors"
	"flag"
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
	c := newChildren(t.TempDir(), 2)
	// An unknown test flag makes the test binary exit 2 at once.
	if _, err := c.start("first", binary, "-test.unknown"); err != nil {
		t.Fatal(err)
	}
	reported := <-c.exited
	if _, err := c.start("second", binary, "-test.unknown"); err != nil {
		t.Fatal(err)
	}
	err = c.stop()
	var stop *stopError
	if err == nil || !errors.As(err, &stop) || !slices.Contains(stop.names, "second") || slices.Contains(stop.names, "first") || stop.exceeded {
		t.Fatalf("stop after %s was reported: %v", reported.name, err)
	}
}

// TestChildAwaitsInterrupt is the child of TestStopLetsAnInterruptedChildExit
// when run with the argument await-interrupt; otherwise it does nothing.
func TestChildAwaitsInterrupt(t *testing.T) {
	if flag.Arg(0) != "await-interrupt" {
		return
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	if _, err := os.Stdout.WriteString("ready\n"); err != nil {
		t.Fatal(err)
	}
	connection, err := net.Dial("tcp", flag.Arg(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-interrupts:
	case <-time.After(30 * time.Second):
		t.Fatal("no interrupt arrived")
	}
	// The pause makes a kill sent after the interrupt land before this exit.
	time.Sleep(500 * time.Millisecond)
}

func TestStopLetsAnInterruptedChildExit(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	c := newChildren(dir, 1)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if _, err := c.start("waiter", binary, "-test.run=^TestChildAwaitsInterrupt$", "--", "await-interrupt", listener.Addr().String()); err != nil {
		t.Fatal(err)
	}
	ready := make(chan error, 1)
	go func() {
		connection, err := listener.Accept()
		if connection != nil {
			connection.Close()
		}
		ready <- err
	}()
	select {
	case err := <-ready:
		if err != nil {
			t.Fatalf("the child's readiness connection: %v", err)
		}
	case <-time.After(20 * time.Second):
		output, err := os.ReadFile(filepath.Join(dir, "waiter.log"))
		if err != nil {
			t.Fatal(err)
		}
		t.Fatalf("the child never became ready: %q", output)
	}
	if err := c.stop(); err != nil {
		t.Fatalf("stop after a clean interrupt: %v", err)
	}
}
