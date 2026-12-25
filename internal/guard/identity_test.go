// The archive folder's identity: what an archive that is away keeps from the
// log, and when the log adopts a folder.

package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// otherID is a valid ID file of another archive.
var otherID = strings.Repeat("0", 32) + "\n"

// owned is a log whose archiver, driven by the test alone, has adopted the
// archive folder and moved one rotated file there.
func owned(t *testing.T) (r *archiver, s Storage) {
	t.Helper()
	dir := t.TempDir()
	cfg := logSettings(Storage{MinFree: 1})
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	// An open log has its own archiver, in the default folder.
	if !l.archive.halt(haltWait) {
		t.Fatal(errArchiverBusy)
	}
	s = cfg.storage
	s.Archive = filepath.Join(t.TempDir(), "archive")
	writeRotation(t, dir, "orders-security.log.2")
	r = newArchiver(l, s)
	r.pass(t.Context())
	if names := folderNames(t, s.Archive); len(names) != 2 || !r.usable.Load() {
		t.Fatalf("the archive holds %v, usable %t; want its ID file and one log file", names, r.usable.Load())
	}
	return r, s
}

func folderNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// unplug puts an empty folder in the archive's place, as the mount point of a
// disconnected disk, and returns the function that brings the archive back.
func unplug(t *testing.T, archive string) (plug func()) {
	t.Helper()
	if err := errors.Join(os.Rename(archive, archive+"-aside"), os.Mkdir(archive, 0o700)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := errors.Join(os.RemoveAll(archive), os.Rename(archive+"-aside", archive)); err != nil {
			t.Fatal(err)
		}
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

// While another folder stands at the archive's path, over a restart too, the
// log stores and counts nothing there, and the real archive takes the files
// once it is back.
func TestAwayArchiveTakesNoFile(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{"empty mount point": "", "another disk": otherID} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, s := owned(t)
			plug := unplug(t, s.Archive)
			want := 0
			if content != "" {
				want = 2
				foreign := errors.Join(os.WriteFile(filepath.Join(s.Archive, identityFile), []byte(content), 0o600),
					os.WriteFile(filepath.Join(s.Archive, "orders-security.log.9.gz"), []byte("foreign"), 0o600))
				if foreign != nil {
					t.Fatal(foreign)
				}
			}
			writeRotation(t, first.live, "orders-security.log.1")
			r := newArchiver(first.log, s)
			r.budget = 1 // anything counted as archived is over it
			r.pass(t.Context())
			if names := folderNames(t, s.Archive); len(names) != want {
				t.Errorf("the folder at the archive's path holds %v, want %d names", names, want)
			}
			state := r.status()
			if state.usable || state.stored != 0 || state.freeArchive != -1 || state.evictions != 0 {
				t.Errorf("state %+v; want an unusable archive, nothing counted, free space unknown and no eviction", state)
			}
			if live, err := securitylog.Scan(r.live, r.log.path); err != nil || len(live) != 1 || !live[0].Packed {
				t.Errorf("the log folder holds %v (%v), want one compressed file", live, err)
			}
			plug()
			r.budget = s.ArchiveBytes
			r.pass(t.Context())
			if names := folderNames(t, s.Archive); len(names) != 3 || !r.usable.Load() {
				t.Errorf("the archive holds %v, usable %t; want both log files once it is back", names, r.usable.Load())
			}
		})
	}
}

// A missing archive folder is not made again: a new one would be empty.
func TestAwayArchiveIsNotMade(t *testing.T) {
	t.Parallel()
	first, s := owned(t)
	if err := os.Rename(s.Archive, s.Archive+"-aside"); err != nil {
		t.Fatal(err)
	}
	r := newArchiver(first.log, s)
	r.pass(t.Context())
	if _, err := os.Stat(s.Archive); !errors.Is(err, fs.ErrNotExist) || r.usable.Load() {
		t.Errorf("folder: %v, usable %t; want neither", err, r.usable.Load())
	}
}

// Each case changes a stopped log's folders; the next start adopts the folder
// at the configured path, or keeps it away.
func TestArchiveAdoption(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(t *testing.T, link string, s *Storage)
		usable bool
		kept   bool // the folder's ID stays
	}{
		"nothing changed": {change: func(*testing.T, string, *Storage) {}, usable: true, kept: true},
		"an archive without an identity": {usable: true, change: func(t *testing.T, link string, s *Storage) {
			remove(t, link)
			remove(t, filepath.Join(s.Archive, identityFile))
		}},
		"a crash between the two files": {usable: true, kept: true, change: func(t *testing.T, link string, _ *Storage) {
			remove(t, link)
			if err := os.WriteFile(link+".tmp", []byte("half"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		"a changed path": {usable: true, kept: true, change: func(t *testing.T, _ string, s *Storage) {
			moved := s.Archive + "-moved"
			if err := os.Rename(s.Archive, moved); err != nil {
				t.Fatal(err)
			}
			s.Archive = moved
		}},
		"a swapped disk": {change: func(t *testing.T, _ string, s *Storage) { unplug(t, s.Archive) }},
		"a swapped disk, its file deleted": {usable: true, change: func(t *testing.T, link string, s *Storage) {
			unplug(t, s.Archive)
			remove(t, link)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first, s := owned(t)
			link := filepath.Join(first.live, "orders-security.archive")
			before := readText(t, filepath.Join(s.Archive, ".fetch-archive"))
			tc.change(t, link, &s)
			r := newArchiver(first.log, s)
			r.pass(t.Context())
			if r.usable.Load() != tc.usable {
				t.Fatalf("usable %t, want %t", r.usable.Load(), tc.usable)
			}
			if !tc.usable {
				return
			}
			id := readText(t, filepath.Join(s.Archive, ".fetch-archive"))
			if (id == before) != tc.kept || len(id) != len(before) {
				t.Errorf("identity %q after %q, want it kept: %t", id, before, tc.kept)
			}
			if held, want := readText(t, link), id+s.Archive+"\n"; held != want {
				t.Errorf("the protection folder names %q, want %q", held, want)
			}
		})
	}
}

// Two processes that adopt one folder at once note the same ID.
func TestTwoLogsAdoptOneFolder(t *testing.T) {
	t.Parallel()
	archive := filepath.Join(t.TempDir(), "archive")
	var logs [2]*archiver
	var first [2]error
	var group sync.WaitGroup
	for i := range logs {
		logs[i] = newArchiver(&securityLog{path: filepath.Join(t.TempDir(), "orders-security.log")}, Storage{Archive: archive})
		group.Go(func() { first[i] = logs[i].own.Claim() })
	}
	group.Wait()
	for i, err := range first {
		if err == nil {
			continue
		}
		// One of the two may lose; its next pass, seconds later, claims again.
		if again := logs[i].own.Claim(); again != nil {
			t.Errorf("claiming: %v, then %v", err, again)
		}
	}
	id := readText(t, filepath.Join(archive, identityFile))
	for _, r := range logs {
		if held, want := readText(t, r.own.Link), id+archive+"\n"; held != want {
			t.Errorf("a protection folder names %q, want %q", held, want)
		}
	}
}

// An archive that is the log folder needs no identity.
func TestLogFolderNeedsNoIdentity(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	r := newArchiver(&securityLog{path: filepath.Join(dir, "orders-security.log")}, Storage{Archive: dir})
	if err := r.probe(); err != nil {
		t.Fatal(err)
	}
	if names := folderNames(t, dir); len(names) != 0 {
		t.Errorf("the log folder holds %v, want no identity", names)
	}
}
