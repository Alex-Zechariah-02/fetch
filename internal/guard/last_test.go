// The files of a name can change between the look that decides about them and the
// act on them: another file is never deleted or replaced for the one before.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// swap puts another file at path that holds what change makes of the present
// content, with the size and time of the present one.
func swap(t *testing.T, path string, change func([]byte)) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(readText(t, path))
	change(data)
	other := path + "-other"
	if err := errors.Join(os.WriteFile(other, data, 0o600), os.Chtimes(other, info.ModTime(), info.ModTime()), os.Rename(other, path)); err != nil {
		t.Fatal(err)
	}
}

// beside runs work, and act while the record that work sends waits for the writer.
func beside(t *testing.T, r *archiver, work func() error, act func()) error {
	t.Helper()
	l := r.log
	defer func() { r.log = l }()
	r.log = &securityLog{path: l.path, limit: l.limit, refuse: l.refuse, evictCh: make(chan entry)}
	done := make(chan error, 1)
	go func() { done <- work() }()
	select {
	case record := <-r.log.evictCh:
		act()
		l.evictCh <- record
	case err := <-done:
		t.Fatalf("the work sent no record (%v)", err)
	}
	return <-done
}

func TestDeletionLooksAtBothFilesLast(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, original, copied string){
		"copy deleted":      func(t *testing.T, _, copied string) { remove(t, copied) },
		"copy damaged":      func(t *testing.T, _, copied string) { swap(t, copied, damagePayload) },
		"original replaced": func(t *testing.T, original, _ string) { swap(t, original, damagePayload) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, _ := owned(t)
			f := securitylog.File{Name: "orders-security.log.3", Dir: r.live}
			writeRotation(t, r.live, f.Name)
			var want string
			err := beside(t, r, func() error { return r.archive(t.Context(), f) }, func() {
				change(t, f.Path(), filepath.Join(r.dir, f.Name+securitylog.PackedSuffix))
				want = readText(t, f.Path())
			})
			if err != nil {
				t.Error(err)
			}
			if got := readText(t, f.Path()); got != want {
				t.Errorf("the original holds %q, want %q", got, want)
			}
		})
	}
}

func TestEvictionLooksAtTheFileLast(t *testing.T) {
	t.Parallel()
	r, _ := owned(t)
	f := securitylog.File{Name: "orders-security.log.3", Dir: r.live}
	writeRotation(t, r.live, f.Name)
	err := beside(t, r, func() error { return r.evict(t.Context(), f, "log_budget", 0) }, func() { swap(t, f.Path(), damagePayload) })
	if !errors.Is(err, securitylog.ErrUnreadable) {
		t.Errorf("evicting the file that changed: %v, want %v, which lets the pass go on", err, securitylog.ErrUnreadable)
	}
	if _, err := os.Stat(f.Path()); err != nil {
		t.Errorf("the other file: %v", err)
	}
}

// Another file gets the name of the copy after the archiver looked at the name.
func TestCopySparesALateFile(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]bool{"free name": false, "over a copy": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			live, archive := t.TempDir(), t.TempDir()
			writeRotation(t, live, "orders-security.log.1")
			src := filepath.Join(live, "orders-security.log.1")
			root, target := opened(t, archive), "orders-security.log.1"+securitylog.PackedSuffix
			if held {
				if _, err := packInto(t.Context(), src, root, unboundedArchive); err != nil {
					t.Fatal(err)
				}
			}
			old, err := vacant(root, target, originalDigest(t, src))
			if err != nil || (old != nil) != held {
				t.Fatalf("the name holds %v (%v), want a copy %t", old, err, held)
			}
			plantFile(t, filepath.Join(archive, "finished.tmp"), "copy")
			plantFile(t, filepath.Join(archive, target), "foreign")
			if _, err := publish(root, "finished.tmp", target, old); !errors.Is(err, errNameTaken) {
				t.Errorf("publishing over the late file: %v, want %v", err, errNameTaken)
			}
			if got := readText(t, filepath.Join(archive, target)); got != "foreign" {
				t.Errorf("the late file holds %q", got)
			}
		})
	}
}
