// The trusted keys file: a read error keeps its cause, and a wrong number of
// keys says how many were found.

package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKeysFileErrorsKeepTheirCause(t *testing.T) {
	t.Parallel()
	ops := []Operation{{ID: "ping", API: "orders", Method: "GET", Target: "/ping", Count: 1, Window: time.Minute}}
	dir := t.TempDir()
	_, err := New(Config{Dir: dir, API: "orders", Operations: ops})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing keys file: %v, want an error wrapping fs.ErrNotExist", err)
	}
	if err := os.WriteFile(filepath.Join(dir, KeysFile), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = New(Config{Dir: dir, API: "orders", Operations: ops})
	if err == nil || strings.Contains(err.Error(), "<nil>") || !strings.Contains(err.Error(), "found 0") {
		t.Fatalf("an empty keys list: %v, want the count found", err)
	}
}
