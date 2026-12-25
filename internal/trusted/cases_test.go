// The shared operator-file cases run against Fetch's checked reader, so
// both sides judge the same layouts, modes and limits alike.

package trusted

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

// fileCase is one row of the shared operator-file table: a layout, a mode,
// a read limit and the check the reader must apply.
type fileCase struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`
	Mode  string `json:"mode"`
	Size  int64  `json:"size"`
	Limit int64  `json:"limit"`
	Check string `json:"check"`
	Read  bool   `json:"read"`
	Unix  bool   `json:"unix"`
}

func TestOperatorFileCases(t *testing.T) {
	t.Parallel()
	table := filepath.Join("testdata", "operator-files.json")
	source, err := os.Open(table)
	if err != nil {
		t.Fatalf("the shared case table: %v", err)
	}
	var rows []fileCase
	decoder := json.NewDecoder(source)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil {
		t.Fatalf("decoding %s: %v", table, err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("%s holds no case", table)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if row.Unix && runtime.GOOS == "windows" {
				t.Skip("the table marks this case unix-only")
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "operator")
			var want []byte
			switch row.Kind {
			case "file":
				want = writeFile(t, path, row.Size, row.Mode)
			case "link":
				target := filepath.Join(dir, "target")
				want = writeFile(t, target, row.Size, row.Mode)
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				makeFIFO(t, path)
			case "missing":
			default:
				t.Fatalf("unknown kind %q", row.Kind)
			}
			var check func(os.FileInfo) error
			switch row.Check {
			case "private":
				check = Private
			case "trusted":
				check = Trusted
			case "none":
			default:
				t.Fatalf("unknown check %q", row.Check)
			}
			got, err := ReadBounded(path, row.Limit, check)
			if row.Read {
				if err != nil {
					t.Fatalf("%s: %v", row.Name, err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s: read %q; want %q", row.Name, got, want)
				}
				return
			}
			if err == nil {
				t.Fatalf("%s: a refused read returned %q", row.Name, got)
			}
			if got != nil {
				t.Errorf("%s: a refused read returned %q", row.Name, got)
			}
		})
	}
}

// writeFile fills the case file and sets its exact mode with Chmod, since
// the umask masks the mode of a file at creation.
func writeFile(t *testing.T, path string, size int64, mode string) []byte {
	t.Helper()
	data := make([]byte, size)
	for i := range data {
		data[i] = byte('a' + i)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	parsed, err := strconv.ParseUint(mode, 8, 32)
	if err != nil {
		t.Fatalf("mode %q: %v", mode, err)
	}
	if err := os.Chmod(path, os.FileMode(parsed)); err != nil {
		t.Fatal(err)
	}
	return data
}
