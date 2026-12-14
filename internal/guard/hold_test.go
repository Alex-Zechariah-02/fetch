// TestDuplicateLogKeepsRecords: a second security log on a held path is
// refused, and the first log keeps every record it committed.

package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A second security log opened on the first log's path is refused, the
// first log keeps every record it committed, and closing the first log
// frees the path for a later open.
func TestDuplicateLogKeepsRecords(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), LogFile("orders"))
	first, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := first.commit(t.Context(), &record{Kind: "request.admitted", Path: "/first"}); err != nil {
		t.Fatal(err)
	}
	second, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err == nil {
		second.close()
		t.Fatal("a second security log opened on a held path")
	}
	if err := first.commit(t.Context(), &record{Kind: "request.admitted", Path: "/second"}); err != nil {
		t.Fatal(err)
	}
	first.close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("the held log holds %d records: %q", len(lines), data)
	}
	if !strings.Contains(lines[0], `"/first"`) || !strings.Contains(lines[1], `"/second"`) {
		t.Fatalf("the held log's records: %q", data)
	}
	third, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	third.close()
}
