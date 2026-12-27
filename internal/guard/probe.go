// Whether the archive folder is the log's own and works: a small write test at each
// pass, and the copies themselves.

package guard

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// oldProbe is what the write test of an earlier version held.
const oldProbe = "\n"

// check asks whether the archive works, at the start of a pass. The write test is
// small, so while copies fail it alone does not make the archive usable again.
func (r *archiver) check(ctx context.Context) {
	cause := r.probe(ctx)
	if ctx.Err() != nil {
		return // A test cut short says nothing about the archive.
	}
	if cause == nil {
		cause = r.failed
	} else {
		r.failed = nil
	}
	r.note(cause)
}

// fail makes the archive unusable until a copy into it works.
func (r *archiver) fail(cause error) {
	r.failed = cause
	r.note(cause)
}

// works notes a copy that worked, and lets the files that rest for the archive's
// fault go on.
func (r *archiver) works() {
	r.missed = ""
	if r.failed == nil {
		return
	}
	r.failed = nil
	r.note(nil)
	for _, p := range r.recorded {
		if p.state == fileNew {
			p.next = time.Time{}
		}
	}
}

// miss notes a copy of f that failed although the folders pass their test. One
// file can be at fault itself; two in a row are the archive's fault.
func (r *archiver) miss(f securitylog.File, cause error) {
	if r.missed != "" && r.missed != f.Name {
		r.fail(cause)
	}
	r.missed = f.Name
}

// takes reports whether a copy of a file is tried. While copies fail, only a file
// that cannot be compressed in the log folder instead is, to see whether they work
// again.
func (r *archiver) takes(moves bool) bool {
	return r.usable.Load() || r.failed != nil && moves
}

// probe checks the archive folder is the log's own, takes a synced write and
// can be listed: files that cannot be listed escape the archive budget.
func (r *archiver) probe(ctx context.Context) (err error) {
	if err := steps(ctx, r.own.Claim, r.measureArchive); err != nil {
		return err
	}
	root, err := r.own.Open()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return steps(ctx, func() error { return r.clearProbe(root) }, func() error { return securitylog.Probe(root) })
}

// steps runs each step in turn until one fails or ctx ends.
func steps(ctx context.Context, all ...func() error) error {
	for _, run := range all {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := run(); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// clearProbe deletes the write test that a crash of an earlier version left under
// a fixed name. A file there that holds anything else, or cannot be read, stays:
// nothing shows that it is the log's.
func (r *archiver) clearProbe(root *os.Root) error {
	name := "." + filepath.Base(r.log.path) + ".probe"
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != int64(len(oldProbe)) || !holds(root, name, oldProbe) {
		return nil
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// holds reports whether the file name in root starts with text.
func holds(root *os.Root, name, text string) bool {
	file, _, err := securitylog.OpenIn(root, name)
	if err != nil {
		return false
	}
	start := make([]byte, len(text))
	_, err = io.ReadFull(file, start)
	return errors.Join(err, file.Close()) == nil && string(start) == text
}
