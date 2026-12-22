// The shared folder cases (securitylogtest) against folderFull: each case's
// files fill a log folder, and a log in refuse mode has room for one more
// file exactly when the case says so.

package guard

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
	"github.com/Alex-Zechariah-02/apiward/securitylog/securitylogtest"
)

func TestSharedFolders(t *testing.T) {
	t.Parallel()
	for _, tc := range securitylogtest.Folders() {
		t.Run(tc.Name, func(t *testing.T) {
			if tc.Files != logFiles {
				t.Fatalf("case %q wants %d files, the log holds %d", tc.Name, tc.Files, logFiles)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, securitylogtest.Active)
			at := time.Date(2026, 12, 20, 9, 15, 4, 0, time.UTC)
			for _, size := range tc.Sizes {
				name := securitylog.RotatedName(path, at)
				if err := os.WriteFile(name, make([]byte, size), 0o600); err != nil {
					t.Fatal(err)
				}
				at = at.Add(time.Millisecond)
			}
			l := &securityLog{path: path, limit: tc.Limit}
			full, err := l.folderFull()
			if err != nil {
				t.Fatal(err)
			}
			if full == tc.Room {
				t.Errorf("folderFull() = %v, want %v", full, !tc.Room)
			}
		})
	}
}
