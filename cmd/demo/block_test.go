// demo block -local holds the demo lock across its read, edit and write of
// the blocked list, so a second command meanwhile is refused, not lost.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

func TestBlockRefusedWhileAnotherCommandHoldsTheLock(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, localFolder)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, guard.BlockedFile)
	if err := os.WriteFile(path, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := lockDemo(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	err = block([]string{"-local", "-home", home, "customer-1"})
	if err == nil || !strings.Contains(err.Error(), "another demo command") {
		t.Fatalf("block while the lock is held: %v, want a lock refusal", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "[]" {
		t.Fatalf("blocked list = %q (%v), want it unchanged", data, err)
	}
}
