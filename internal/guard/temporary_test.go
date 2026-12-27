// The archiver's temporary files take new names: files that others keep beside
// them stay as they are, and what a crash left goes.

package guard

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// temporaries lists the unfinished copies of the archived file target.
func temporaries(t *testing.T, target string) []string {
	t.Helper()
	found, err := filepath.Glob(target + ".*tmp")
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// plantFile puts a file that holds text at path.
func plantFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTransferSparesOtherFiles(t *testing.T) {
	t.Parallel()
	for name, move := range map[string]bool{"compressed": false, "moved": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			live, archive := t.TempDir(), t.TempDir()
			f := securitylog.File{Name: "orders-security.log.1", Dir: live}
			writeRotation(t, live, f.Name)
			target := f.Name + securitylog.PackedSuffix
			if move {
				e, err := pack(t.Context(), f.Path(), live, unboundedArchive)
				if err != nil {
					t.Fatal(err)
				}
				f = securitylog.File{Name: target, Dir: live, Bytes: e.Archived, Packed: true}
			}
			// A second name of a file outside the archive, at the name that earlier versions used.
			outside := filepath.Join(live, "outside")
			plantFile(t, outside, "mine")
			if err := os.Link(outside, filepath.Join(archive, target+".tmp")); err != nil {
				t.Fatal(err)
			}
			plantFile(t, filepath.Join(archive, target+".123.tmp"), "half")
			plantFile(t, filepath.Join(archive, "orders-security.log.1.77.tmp"), "half")
			other := filepath.Join(archive, target+".notes.tmp")
			plantFile(t, other, "mine")
			var err error
			if move {
				_, err = place(t.Context(), f, opened(t, archive))
			} else {
				_, err = packInto(t.Context(), f.Path(), opened(t, archive), unboundedArchive)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{outside, other} {
				if got := readText(t, path); got != "mine" {
					t.Errorf("%s holds %q, want it unchanged", path, got)
				}
			}
			if names := folderNames(t, archive); len(names) != 2 {
				t.Errorf("the archive holds %v, want the copy and %s", names, other)
			}
		})
	}
}

// The write test of the archive opens no file that is there, and deletes only
// what a write test of this or an earlier version left.
func TestProbeSparesOtherFiles(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		text string
		kept bool
	}{"another file": {"mine", true}, "a leftover": {"\n", false}, "another file of one byte": {"X", true}, "an empty file": {"", true}, "a longer file": {"\nmine", true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, s := owned(t)
			fixed := filepath.Join(s.Archive, "."+filepath.Base(r.log.path)+".probe")
			outside := filepath.Join(t.TempDir(), "outside")
			plantFile(t, outside, tc.text)
			if err := os.Link(outside, fixed); err != nil {
				t.Fatal(err)
			}
			left := filepath.Join(s.Archive, ".probe.123.tmp")
			plantFile(t, left, "\n")
			old := time.Now().Add(-24 * time.Hour)
			if err := os.Chtimes(left, old, old); err != nil {
				t.Fatal(err)
			}
			if err := r.probe(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := readText(t, outside); got != tc.text {
				t.Errorf("the file behind the write test's name holds %q, want %q", got, tc.text)
			}
			if _, err := os.Stat(fixed); (err == nil) != tc.kept {
				t.Errorf("the file at the earlier name: %v, want it kept %t", err, tc.kept)
			}
			if _, err := os.Stat(left); !os.IsNotExist(err) {
				t.Errorf("the leftover write test is still there (%v)", err)
			}
		})
	}
}
