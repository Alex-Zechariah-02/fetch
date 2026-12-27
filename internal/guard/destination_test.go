// What holds the archive name of a rotated file decides whether its copy is
// published there. A name that another file or a folder holds keeps the
// rotated file in the log folder, and the pass goes on to the next one.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestArchiveDestinations(t *testing.T) {
	t.Parallel()
	const first, second = "orders-security-2026-01-01T00-00-00.000.log", "orders-security-2026-01-02T00-00-00.000.log"
	line := func(day string) []byte {
		return []byte(`{"kind":"request.admitted","time":"2026-01-` + day + `T00:00:00Z"}` + "\n")
	}
	// packed publishes content under the archive name of the first file.
	packed := func(t *testing.T, archive string, content []byte) {
		t.Helper()
		src := filepath.Join(t.TempDir(), first)
		if err := os.WriteFile(src, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := pack(t.Context(), src, archive, unboundedArchive); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		hold  func(t *testing.T, archive string)
		taken bool
	}{
		{"absent", func(*testing.T, string) {}, false},
		{"same original", func(t *testing.T, archive string) { packed(t, archive, line("01")) }, false},
		{"different original", func(t *testing.T, archive string) { packed(t, archive, line("09")) }, true},
		{"folder", func(t *testing.T, archive string) {
			if err := os.Mkdir(filepath.Join(archive, first+securitylog.PackedSuffix), 0o700); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			archive := filepath.Join(dir, "archive")
			if err := os.Mkdir(archive, 0o700); err != nil {
				t.Fatal(err)
			}
			tc.hold(t, archive)
			l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
			if err != nil {
				t.Fatal(err)
			}
			defer l.close()
			for name, day := range map[string]string{first: "01", second: "02"} {
				if err := os.WriteFile(filepath.Join(dir, name), line(day), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err = vacant(opened(t, archive), first+securitylog.PackedSuffix, originalDigest(t, filepath.Join(dir, first)))
			if errors.Is(err, errNameTaken) != tc.taken {
				t.Errorf("vacant = %v, want errNameTaken %t", err, tc.taken)
			}
			newArchiver(l, Storage{Archive: archive, MinFree: 1}).pass(t.Context())
			_, kept := os.Stat(filepath.Join(dir, first+securitylog.PackedSuffix))
			if (kept == nil) != tc.taken {
				t.Errorf("a packed copy in the log folder: %t, want %t", kept == nil, tc.taken)
			}
			if _, err := os.Stat(filepath.Join(archive, second+securitylog.PackedSuffix)); err != nil {
				t.Errorf("the pass did not archive the next file: %v", err)
			}
		})
	}
}

func originalDigest(t *testing.T, path string) string {
	t.Helper()
	r, err := describe(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return r.Digest
}
