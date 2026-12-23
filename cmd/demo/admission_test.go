// demo run's reading of gateway.log: each read continues where the last one
// ended, an over-long line is skipped rather than ending the start, and later
// admission changes are reported. Also the start-up refusals of a busy
// address or another port offset, and the bound on a child's log.

package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAdmissionReturnsEventsAfterStart(t *testing.T) {
	t.Parallel()
	events := []logEvent{
		{Message: "protected admission", Admission: "ready"},
		{Message: "protected admission unavailable", Reason: "generation_expired"},
	}
	status, rest := admission(events)
	if status != "ready" {
		t.Fatalf("status %q", status)
	}
	changes := admissionChanges(rest)
	if len(changes) != 1 || changes[0] != "gateway: protected admission unavailable (generation_expired)" {
		t.Fatalf("changes %q", changes)
	}
}

func TestGatewayLogContinuesAndSkipsLongLines(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gateway.log")
	earlier := `{"msg":"protected admission","admission":"ready"}` + "\n"
	long := `{"msg":"protected admission","admission":"rejected","reason":"` + strings.Repeat("x", logLine) + `"}` + "\n"
	start := `{"msg":"protected admission","admission":"bootstrap_locked"}` + "\n" + `{"msg":"protected ad`
	if err := os.WriteFile(path, []byte(earlier+long+start), 0o600); err != nil {
		t.Fatal(err)
	}
	log := &gatewayLog{path: path, offset: int64(len(earlier))}
	events, err := log.next()
	status, rest := admission(events)
	if err != nil || status != "bootstrap_locked" || len(rest) != 0 {
		t.Fatalf("start: %q %v, rest %v", status, err, rest)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`mission unavailable","reason":"generation_expired"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	events, err = log.next()
	status, rest = admission(events)
	if err != nil || status != "" || len(rest) != 0 {
		t.Fatalf("second read repeated the start: %q %v, rest %v", status, err, rest)
	}
	if changes := admissionChanges(events); len(changes) != 1 || !strings.Contains(changes[0], "generation_expired") {
		t.Fatalf("changes %q", changes)
	}
}

func TestCheckFreeRefusesABoundAddress(t *testing.T) {
	t.Parallel()
	// 127.0.0.2 avoids ephemeral port collisions with parallel tests on 127.0.0.1.
	listener, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := checkFree([]string{address}); err == nil {
		t.Fatal("an address in use counted as free")
	}
	listener.Close()
	// Another test process may bind the released port: try up to four fresh closed ports first.
	for range 4 {
		if checkFree([]string{address}) == nil {
			return
		}
		address = closedAddress(t)
	}
	if err := checkFree([]string{address}); err != nil {
		t.Fatalf("a closed address: %v", err)
	}
}

func closedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func TestCheckOffsetRefusesAnotherOffset(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(admin string) {
		if err := os.WriteFile(filepath.Join(dir, configFile), indented(map[string]any{"gateway": map[string]string{"admin_listen": admin}}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(adminListen)
	if err := checkOffset(dir); err != nil {
		t.Fatalf("same offset: %v", err)
	}
	write("127.0.0.1:1")
	if err := checkOffset(dir); err == nil || !errors.Is(err, errPortOffset) {
		t.Fatalf("another offset: %v", err)
	}
}

// A run under another offset stops before it replaces the call keys that the
// running services share.
func TestRunRefusesAnotherOffsetFirst(t *testing.T) {
	t.Parallel()
	dir := operatorTestState(t)
	if err := runDemo(t.Context(), dir, t.TempDir(), "", "", "", false, nil); !errors.Is(err, errPortOffset) {
		t.Fatalf("a deployment of another offset: %v", err)
	}
}

func TestChildLogIsBounded(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "child.log"), make([]byte, logLimit), 0o600); err != nil {
		t.Fatal(err)
	}
	c := newChildren(dir)
	start, err := c.start("child", binary, "-test.run=^$")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case exit := <-c.exited:
		if exit.err != nil {
			t.Fatalf("the child exited with %v", exit.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the child never exited")
	}
	previous, err := os.Stat(filepath.Join(dir, "child.previous.log"))
	if err != nil || previous.Size() != logLimit || start != 0 {
		t.Fatalf("the full log was not moved aside: %v, start %d", err, start)
	}
}
