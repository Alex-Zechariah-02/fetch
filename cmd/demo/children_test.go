// The internal call keys a run writes: one new key per calling service,
// named as the services read them, replaced on each run; and stop's report of
// the children whose exit no watcher received.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

func TestNewKeysServeEachService(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := newKeys(dir); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(filepath.Join(dir, "orders.key"))
	if err != nil {
		t.Fatal(err)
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
	again, err := os.ReadFile(filepath.Join(dir, "orders.key"))
	if err != nil || bytes.Equal(first, again) {
		t.Errorf("a new run kept the old orders key: %v", err)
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
	if err == nil || !strings.Contains(err.Error(), "second stopped") || strings.Contains(err.Error(), "first") || strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("stop after %s was reported: %v", reported.name, err)
	}
}
