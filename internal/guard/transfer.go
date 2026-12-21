// Archive transfers check room before publication, account for a replaced copy and never replace a different file of the same name.

package guard

import (
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

const unboundedArchive int64 = math.MaxInt64

var errArchiveFull = errors.New("security log archive capacity exhausted")

var errNameTaken = errors.New("security log archive holds a different file of that name")

func (r *archiver) store(f securitylog.File, dir string) (record, error) {
	name := f.Plain() + securitylog.PackedSuffix
	occupied, err := archiveSize(filepath.Join(dir, name))
	if err != nil {
		return record{}, err
	}
	room := unboundedArchive
	if r.log.refuse && r.budget > 0 {
		// An interrupted pass may already have published the destination.
		room = max(0, r.budget-r.stored.Load()) + occupied
	}
	var e record
	switch {
	case f.Packed && f.Bytes <= room:
		e, err = place(f, dir)
	case !f.Packed && room > 0:
		e, err = pack(f.Path(), dir, room)
	default:
		return record{}, errArchiveFull
	}
	// The copy occupies space after rename even if the directory sync failed.
	if e.Archived > 0 {
		r.stored.Add(e.Archived - occupied)
	}
	return e, err
}

// vacant reports whether a copy of the original with SHA-256 digest may be published at target: the name is free, or it holds a copy of the same original.
func vacant(target, digest string) error {
	info, err := os.Lstat(target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		// No file holds the name: the rename that publishes the copy fails on it.
		return nil
	}
	r, err := header(target)
	if err != nil {
		return errors.Join(errNameTaken, err)
	}
	if r.Digest != digest {
		return errNameTaken
	}
	return nil
}

func archiveSize(path string) (int64, error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, nil
	case err != nil:
		return 0, err
	case info.Mode().IsRegular():
		return info.Size(), nil
	default:
		return 0, nil
	}
}

// place copies a compressed file and returns the description in its header.
func place(f securitylog.File, dir string) (record, error) {
	e, err := header(f.Path())
	if err != nil {
		return record{}, err
	}
	target := filepath.Join(dir, f.Name)
	if err := vacant(target, e.Digest); err != nil {
		return record{}, err
	}
	temporary := target + ".tmp"
	if err := copyFile(f.Path(), temporary); err != nil {
		return record{}, errors.Join(err, os.Remove(temporary))
	}
	if err := rename(temporary, target); err != nil {
		return record{}, errors.Join(err, os.Remove(temporary))
	}
	e.Archived = f.Bytes
	return e, syncDir(dir)
}

func copyFile(src, dst string) (err error) {
	// #nosec G304 -- a file in the configured security log folder
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	// #nosec G304 -- a copy in the configured archive folder
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}
