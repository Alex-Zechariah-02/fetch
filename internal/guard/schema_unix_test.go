// A newest rotated file that this user may not read, on Unix where a mode forbids it.

//go:build unix

package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestUnreadableNewestFileStopsTheStart(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	for _, name := range []string{newerFile, newerFile + ".gz"} {
		dir := planted(t, map[string]string{name: versioned})
		if err := os.Chmod(filepath.Join(dir, name), 0); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, LogFile("orders"))
		l, err := openStored(t.Context(), path, Storage{}.withDefaults(dir))
		if err != nil {
			t.Fatal(err)
		}
		if err := l.openError(); !l.unavailable() || !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s: the log is not open for %v, want the refused read", name, err)
		}
		l.close()
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the start made an active file: %v", name, err)
		}
	}
}
