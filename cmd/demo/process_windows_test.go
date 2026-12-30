// The private demonstration directory on Windows: its access list is its own,
// and neither the directory nor a file in it opens to a broad group. And the
// interrupt of a child, which goes to a process ID.

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"golang.org/x/sys/windows"
)

// broadAccess matches an access entry for authenticated users, users or everyone.
var broadAccess = regexp.MustCompile(`;;;(AU|BU|WD)\)`)

// Windows gives the ID of an ended process to a later one, which the demonstration
// did not start.
func TestEndedChildIsNotInterrupted(t *testing.T) {
	t.Parallel()
	child := exec.Command("cmd", "/c", "exit 0")
	newProcessGroup(child)
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	if err := interruptProcess(child); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("the interrupt of an ended child: %v, want %v", err, os.ErrProcessDone)
	}
}

func TestPrivateDirectoryDACL(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "private")
	if err := privateDirectory(dir); err != nil {
		t.Fatal(err)
	}
	paths := []string{dir}
	for _, name := range []string{privateKeyFile, configFile, "state.db-wal", "state.db-shm", "backup.db", "backup.db.manifest.json", "audit.log.1"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("test-owned access probe"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	for _, path := range paths {
		descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		control, _, err := descriptor.Control()
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if path == dir && control&windows.SE_DACL_PROTECTED == 0 {
			t.Error("the directory inherits its parent's access list")
		}
		// An absent list gives everyone full access.
		if list, _, err := descriptor.DACL(); err != nil || list == nil {
			t.Errorf("%s has no access list: %v", path, err)
		}
		if text := descriptor.String(); broadAccess.MatchString(text) {
			t.Errorf("%s opens to a broad group: %s", path, text)
		}
	}
}
