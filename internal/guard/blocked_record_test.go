// The record of a replaced blocked list tells which list is in force.

package guard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Two lists of one length leave two records that differ, each with the SHA-256
// of the file that its replacement wrote.
func TestBlockedRecordNamesTheList(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.close)
	g := &Guard{api: "orders", log: log, blockedFile: settingsFile{path: filepath.Join(dir, BlockedFile)}}
	var want []string
	// The spaces show that the bytes of the file count, not the accounts in it.
	for _, list := range []string{`[ "cust-001" ]`, `[ "cust-002" ]`} {
		w := httptest.NewRecorder()
		g.Blocked(w, httptest.NewRequest(http.MethodPut, "/blocked", strings.NewReader(list)))
		if w.Code != http.StatusNoContent {
			t.Fatalf("replacing the list: %d", w.Code)
		}
		data, err := os.ReadFile(g.blockedFile.path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		want = append(want, hex.EncodeToString(sum[:]))
	}
	var got []string
	for _, r := range fileRecords(t, log.path) {
		if r.Kind != kindBlocked {
			continue
		}
		if r.Accounts != 1 {
			t.Errorf("a record counts %d accounts, want 1", r.Accounts)
		}
		got = append(got, r.Digest)
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] || got[0] == got[1] {
		t.Errorf("the records name %v, want %v", got, want)
	}
}

// A client that leaves cannot take back the list, so its record is saved.
func TestBlockedRecordOutlivesItsClient(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.close)
	g := &Guard{api: "orders", log: log, blockedFile: settingsFile{path: filepath.Join(dir, BlockedFile)}}
	gone, leave := context.WithCancel(t.Context())
	leave()
	for range 20 { // a wait that has ended wins only sometimes
		w := httptest.NewRecorder()
		g.Blocked(w, httptest.NewRequestWithContext(gone, http.MethodPut, "/blocked", strings.NewReader("[]")))
		if w.Code != http.StatusNoContent {
			t.Errorf("replacing the list: %d", w.Code)
		}
	}
	if n := count(fileRecords(t, log.path), kindBlocked); n != 20 {
		t.Errorf("%d records, want one for each of the 20 lists", n)
	}
}
