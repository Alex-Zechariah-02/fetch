// A blocked list whose file was replaced is in force even when the folder
// sync after the rename fails, so the list in force and the file agree.

package guard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestBlockedListInForceAfterRenameWhenFolderSyncFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the folder's mode bits")
	}
	g, _ := testGuard(t)
	defer g.log.close()
	dir := t.TempDir()
	g.blockedFile.path = filepath.Join(dir, BlockedFile)
	// Write and search, no read: the rename succeeds, opening the folder for its sync fails.
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Error(err)
		}
	})
	w := httptest.NewRecorder()
	g.Blocked(w, httptest.NewRequest(http.MethodPut, "/blocked", bytes.NewReader([]byte(`["cust-002"]`))))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("replacement with a failed folder sync answered %d", w.Code)
	}
	stored, err := os.ReadFile(g.blockedFile.path)
	if err != nil || string(stored) != `["cust-002"]` {
		t.Fatalf("the file was not replaced: %q %v", stored, err)
	}
	if !(*g.blocked.Load())["cust-002"] {
		t.Fatal("the list in force disagrees with the replaced file")
	}
	if n := count(fileRecords(t, g.log.path), kindBlocked); n != 1 {
		t.Errorf("%d records of the list in force, want 1", n)
	}
}
