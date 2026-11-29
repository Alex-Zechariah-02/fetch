// An archive folder whose files cannot be listed is not usable: its budget
// could not be enforced, so rotated files stay in the log folder instead.

package guard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveProbeRefusesUnlistableFolder(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder's mode bits")
	}
	live, archive := t.TempDir(), t.TempDir()
	l := &securityLog{path: filepath.Join(live, "orders-security.log")}
	r := newArchiver(l, Storage{Archive: archive}, defaultReservePause)
	if !r.probe() {
		t.Fatal("a writable, listable archive folder failed the probe")
	}
	// Write and search, no read: a file can be created and removed, not listed.
	if err := os.Chmod(archive, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(archive, 0o700); err != nil {
			t.Error(err)
		}
	})
	if r.probe() {
		t.Fatal("an archive folder that cannot be listed passed the probe")
	}
}
