// Copies that fail although the archive folder takes a small write: whose fault it
// is.

package guard

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestCopiesThatFailMakeTheArchiveUnusable(t *testing.T) {
	t.Parallel()
	unknown := errors.New("unknown")
	for name, tc := range map[string]struct {
		names  []string // the files whose copies fail, one after another
		cause  error
		usable bool
	}{
		"one file twice":     {names: []string{"3", "3"}, cause: unknown, usable: true},
		"two files in a row": {names: []string{"3", "4"}, cause: unknown},
		"no space":           {names: []string{"3"}, cause: fullDisk()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := owned(t)
			for _, number := range []string{"3", "4", "5"} {
				writeRotation(t, r.live, "orders-security.log."+number)
			}
			for _, number := range tc.names {
				f := securitylog.File{Name: "orders-security.log." + number, Dir: r.live}
				p, _, err := r.begin(f)
				if err == nil {
					err = r.decide(t.Context(), f, p, fmt.Errorf("%w: %w", errStore, tc.cause))
				}
				if err != nil {
					t.Fatalf("the pass ends: %v", err)
				}
			}
			r.check(t.Context()) // the small write works
			if r.usable.Load() != tc.usable {
				t.Fatalf("the archive is usable %t, want %t", r.usable.Load(), tc.usable)
			}
			if tc.usable {
				return
			}
			// A plain file is compressed in the log folder; moving that one shows that copies work.
			for range 3 {
				r.pass(t.Context())
			}
			if left, err := rotatedFiles(t.Context(), r.log.path, ""); err != nil || !r.usable.Load() || len(left) != 0 {
				t.Errorf("once copies work: usable %t, %v left in the log folder (%v); want it usable and none", r.usable.Load(), left, err)
			}
		})
	}
}

// Only what a file holds is damage; the system can refuse a whole file.
func TestReadErrorIsNoDamage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		put  func(path string) error
		want error
	}{
		"not readable": {func(path string) error { return os.Mkdir(path, 0o700) }, errUnread},
		"not gzip":     {func(path string) error { return os.WriteFile(path, []byte("text"), 0o600) }, errDamaged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := securitylog.File{Name: "orders-security.log.1" + securitylog.PackedSuffix, Dir: t.TempDir(), Packed: true}
			if err := tc.put(f.Path()); err != nil {
				t.Fatal(err)
			}
			if _, err := place(t.Context(), f, opened(t, t.TempDir())); !errors.Is(err, tc.want) {
				t.Errorf("reading the file: %v, want %v", err, tc.want)
			}
		})
	}
}
