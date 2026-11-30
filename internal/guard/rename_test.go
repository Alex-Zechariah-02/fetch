// rename's contract on every platform: it replaces an existing file and
// leaves no file at the old name, also on a path past Windows's plain limit.

package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenameReplacesAnExistingFile(t *testing.T) {
	renameOver(t, t.TempDir())
}

func TestRenameOnALongPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("d", 100), strings.Repeat("e", 100), strings.Repeat("f", 100))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	renameOver(t, dir)
}

func renameOver(t *testing.T, dir string) {
	t.Helper()
	from, to := filepath.Join(dir, "new"), filepath.Join(dir, "current")
	if err := os.WriteFile(from, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rename(from, to); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(to); err != nil || string(got) != "new" {
		t.Fatalf("renamed file holds %q, %v", got, err)
	}
	if _, err := os.Lstat(from); !os.IsNotExist(err) {
		t.Fatalf("the old name is still there: %v", err)
	}
}
