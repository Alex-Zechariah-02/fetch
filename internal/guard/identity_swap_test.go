// Another disk that takes the archive's path in the middle of an operation gets
// nothing and loses nothing.

package guard

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// opened is dir as an open folder until the test ends.
func opened(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	})
	return root
}

// aim makes link name the folder target, as a mount puts another disk at a path.
func aim(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Error(err)
		return
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(target, link); err != nil {
			t.Error(err)
		}
		return
	}
	// A junction needs no privilege, unlike a symbolic link.
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Errorf("mklink: %v: %s", err, out)
	}
}

// foreignText is what each log file on the other disk holds.
const foreignText = "of another log"

// linked is owned with an archiver that reaches the archive folder real through
// a link. swap puts another disk, which holds a file named name, at the link.
func linked(t *testing.T, name string) (r *archiver, real string, swap func(), other string) {
	t.Helper()
	first, s := owned(t)
	real, other = s.Archive, filepath.Join(t.TempDir(), "other")
	foreign := errors.Join(os.Mkdir(other, 0o700), os.WriteFile(filepath.Join(other, identityFile), []byte(otherID), 0o600),
		os.WriteFile(filepath.Join(other, name), []byte(foreignText), 0o600))
	if foreign != nil {
		t.Fatal(foreign)
	}
	s.Archive = filepath.Join(filepath.Dir(real), "link")
	aim(t, s.Archive, real)
	r = newArchiver(first.log, s)
	r.pass(t.Context())
	if !r.usable.Load() {
		t.Fatal("the archive behind the link is not usable")
	}
	return r, real, func() { aim(t, s.Archive, other) }, other
}

// untouched checks that the other disk holds what linked wrote and nothing else.
func untouched(t *testing.T, other, name string) {
	t.Helper()
	if names := folderNames(t, other); len(names) != 2 {
		t.Errorf("the other disk holds %v, want its ID file and %s", names, name)
	}
	if got := readText(t, filepath.Join(other, name)); got != foreignText {
		t.Errorf("%s on the other disk holds %q, want it unchanged", name, got)
	}
}

// checkedContext calls check before each answer of Err, which a copy asks between its reads.
type checkedContext struct {
	context.Context
	check func()
}

func (c *checkedContext) Err() error {
	c.check()
	return c.Context.Err()
}

func TestCopyStaysOffAnotherDisk(t *testing.T) {
	t.Parallel()
	const waiting = "orders-security.log.1"
	name := waiting + securitylog.PackedSuffix
	r, real, swap, other := linked(t, name)
	f := securitylog.File{Name: waiting, Dir: r.live}
	plantFile(t, f.Path(), string(appendRecord(nil, &record{Kind: kindAdmitted})))
	swapped := false
	ctx := &checkedContext{Context: t.Context(), check: func() {
		if !swapped && len(temporaries(t, filepath.Join(real, name))) > 0 {
			swapped = true
			swap()
		}
	}}
	if err := r.archive(ctx, f); !errors.Is(err, securitylog.ErrAway) {
		t.Errorf("archiving: %v, want %v", err, securitylog.ErrAway)
	}
	if !swapped {
		t.Fatal("the copy ended before the disk could go")
	}
	untouched(t, other, name)
	if _, err := os.Stat(f.Path()); err != nil {
		t.Errorf("the original: %v", err)
	}
}

// The disk goes between the eviction's record and the deletion: the recorded
// file is the one deleted.
func TestEvictionStaysOffAnotherDisk(t *testing.T) {
	t.Parallel()
	const name = "orders-security.log.2" + securitylog.PackedSuffix
	r, real, swap, other := linked(t, name)
	files, err := r.listed(t.Context())
	if err != nil || len(files) != 1 || files[0].Name != name {
		t.Fatalf("listed %v (%v), want %s", files, err, name)
	}
	// The test is the writer: the disk goes while it writes the record.
	log := &securityLog{path: r.log.path, evictCh: make(chan entry)}
	r.log = log
	go func() {
		select {
		case <-t.Context().Done():
		case e := <-log.evictCh:
			e.state.Store(entryTaken)
			swap()
			e.done <- nil
		}
	}()
	if err := r.evict(t.Context(), files[0], "archive_budget", 0); err != nil {
		t.Errorf("evicting: %v", err)
	}
	untouched(t, other, name)
	if _, err := os.Stat(filepath.Join(real, name)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the recorded file is still in the archive (%v)", err)
	}
}

// A listing of a folder that is not the archive is not counted.
func TestAwayArchiveIsNotMeasured(t *testing.T) {
	t.Parallel()
	r, _, swap, _ := linked(t, "orders-security.log.9"+securitylog.PackedSuffix)
	before := r.stored.Load()
	swap()
	if err := r.measureArchive(); !errors.Is(err, securitylog.ErrAway) {
		t.Errorf("measuring: %v, want %v", err, securitylog.ErrAway)
	}
	if got := r.stored.Load(); got != before || got == 0 {
		t.Errorf("%d bytes counted, want the last reading %d", got, before)
	}
}

// Serial: captureStderr swaps the process's os.Stderr.
// The disk goes inside a pass, and the next pass finds it away too.
func TestDisconnectInsideAPassIsSaidOnce(t *testing.T) {
	r, real, swap, _ := linked(t, "orders-security.log.9"+securitylog.PackedSuffix)
	for _, name := range []string{"orders-security-2026-01-01T00-00-00.000.log", "orders-security-2026-01-02T00-00-00.000.log"} {
		writeRotation(t, r.live, name)
	}
	printed := captureStderr(t, func() {
		r.log.mu.Lock() // holds the pass at its first record
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.pass(t.Context())
		}()
		waitUntil(t, "the first copy", func() bool { return len(folderNames(t, real)) >= 3 })
		swap()
		r.log.mu.Unlock()
		<-done
		r.report(r.own.Check())
		r.pass(t.Context())
	})
	if n := strings.Count(printed, "is not the folder that"); n != 1 {
		t.Errorf("the cause was printed %d times, want once:\n%s", n, printed)
	}
}
