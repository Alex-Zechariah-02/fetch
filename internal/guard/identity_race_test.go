// The archive's disk goes between two steps of a pass: no listing, copy or
// eviction then counts, and the operator is told once.

package guard

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// A listing during which the disk goes, or comes back, never counts as whole.
func TestListingStraddlesADisconnect(t *testing.T) {
	t.Parallel()
	for name, goes := range map[string]bool{"goes": true, "comes back": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, s := owned(t)
			change := func() { unplug(t, s.Archive) }
			if !goes {
				change = unplug(t, s.Archive)
			}
			files, err := r.whole(t.Context(), func(ctx context.Context, active, archive string) ([]securitylog.File, error) {
				change()
				return rotatedFiles(ctx, active, archive)
			})
			if !errors.Is(err, securitylog.ErrAway) {
				t.Errorf("listed %v (%v), want %v", files, err, securitylog.ErrAway)
			}
		})
	}
}

// The disk can go after the last listing: a file of the picked name on another
// disk stays, and no record says that it was evicted.
func TestEvictionNeedsTheOwnArchive(t *testing.T) {
	t.Parallel()
	r, s := owned(t)
	files, err := r.listed(t.Context())
	if err != nil || len(files) != 1 || !files[0].Archived {
		t.Fatalf("listed %v (%v), want the archived file", files, err)
	}
	if err := os.WriteFile(filepath.Join(s.Archive, identityFile), []byte(otherID), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.evict(t.Context(), files[0], "archive_budget", 0); !errors.Is(err, securitylog.ErrAway) {
		t.Errorf("evicting: %v, want %v", err, securitylog.ErrAway)
	}
	if _, err := os.Stat(files[0].Path()); err != nil {
		t.Errorf("the file on the other disk: %v", err)
	}
	if n := count(fileRecords(t, r.log.path), kindEvicted); n != 0 {
		t.Errorf("%d evictions recorded, want none", n)
	}
}

// The original stays when the archive's ID changes before the copy or during it;
// identity_swap_test.go puts another folder at the path.
func TestCopyNeedsTheOwnArchive(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]bool{"gone before the copy": false, "gone during the copy": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, s := owned(t)
			f := securitylog.File{Name: "orders-security.log.1", Dir: r.live}
			// Another disk at the path is a folder with another ID.
			swap := func() error {
				return os.WriteFile(filepath.Join(s.Archive, identityFile), []byte(otherID), 0o600)
			}
			copies := 0
			swapped := make(chan error, 1)
			if during {
				copies = 1
				// Large enough that compressing it outlasts the watch for its temporary file.
				line := appendRecord(nil, &record{Kind: kindAdmitted})
				if err := os.WriteFile(f.Path(), bytes.Repeat(line, 64<<20/len(line)), 0o600); err != nil {
					t.Fatal(err)
				}
				temporary := filepath.Join(s.Archive, f.Name+securitylog.PackedSuffix+".*.tmp")
				go func() {
					tick := time.NewTicker(time.Millisecond)
					defer tick.Stop()
					for {
						select {
						case <-t.Context().Done():
							return
						case <-tick.C:
						}
						if found, err := filepath.Glob(temporary); err == nil && len(found) > 0 {
							swapped <- swap()
							return
						}
					}
				}()
			} else {
				writeRotation(t, r.live, f.Name)
				swapped <- swap()
			}
			if err := r.archive(t.Context(), f); !errors.Is(err, securitylog.ErrAway) {
				t.Errorf("archiving: %v, want %v", err, securitylog.ErrAway)
			}
			select {
			case err := <-swapped:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("the copy ended before the disk could go")
			}
			if _, err := os.Stat(f.Path()); err != nil {
				t.Errorf("the original: %v", err)
			}
			if names := folderNames(t, s.Archive); len(names) != 2+copies {
				t.Errorf("the other disk holds %v, want %d copies more than before", names, copies)
			}
			if n := count(fileRecords(t, r.log.path), kindArchived); n != 1 {
				t.Errorf("%d files recorded as archived, want only the first", n)
			}
		})
	}
}

// Serial: captureStderr swaps the process's os.Stderr.
// Every change is said once, with what the operator does, also when the archive
// failed for another cause before.
func TestAwayArchiveIsSaidOnce(t *testing.T) {
	r, s := owned(t)
	plug := unplug(t, s.Archive)
	passes := func() string {
		return captureStderr(t, func() {
			r.pass(t.Context())
			r.pass(t.Context())
		})
	}
	cause := r.own.Check()
	want := "security log archive folder " + s.Archive + " unavailable; rotated files are compressed in the log folder: " + cause.Error() + "\n"
	if !strings.Contains(want, "delete that file and start again") {
		t.Errorf("the cause %q does not say what the operator does", cause)
	}
	if got := passes(); got != want {
		t.Errorf("two passes printed %q, want %q", got, want)
	}
	plug()
	if got, back := passes(), "security log archive folder "+s.Archive+" available again\n"; got != back {
		t.Errorf("two passes printed %q, want %q", got, back)
	}
	captureStderr(t, func() { r.note(os.ErrPermission) })
	unplug(t, s.Archive)
	if got := passes(); got != want {
		t.Errorf("two passes after another failure printed %q, want %q", got, want)
	}
}
