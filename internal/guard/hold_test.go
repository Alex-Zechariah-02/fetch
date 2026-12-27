// TestDuplicateLogKeepsRecords: a second security log on a held path is
// refused, and the first log keeps every record it committed.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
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
	if !errors.Is(err, securitylog.ErrHeld) {
		if second != nil {
			second.close()
		}
		t.Fatalf("second open on held path = %v, want securitylog.ErrHeld", err)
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

func TestGuardRefusesUnsafeFiles(t *testing.T) {
	t.Parallel()
	t.Run("hard-linked active file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, LogFile("orders"))
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(path, filepath.Join(dir, "extra.log")); err != nil {
			t.Fatal(err)
		}
		if l, err := openLog(t.Context(), path, logSettings(Storage{})); !errors.Is(err, securitylog.ErrUnsafe) {
			if l != nil {
				l.close()
			}
			t.Fatalf("openLog on hard-linked active file = %v, want securitylog.ErrUnsafe", err)
		}
	})
	t.Run("directory at lock path", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		path := filepath.Join(dir, LogFile("orders"))
		if err := os.Mkdir(path+".lock", 0o700); err != nil {
			t.Fatal(err)
		}
		if l, err := openLog(t.Context(), path, logSettings(Storage{})); !errors.Is(err, securitylog.ErrUnsafe) {
			if l != nil {
				l.close()
			}
			t.Fatalf("openLog with directory lock = %v, want securitylog.ErrUnsafe", err)
		}
	})
}
