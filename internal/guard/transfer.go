// Archive transfers check room before publication, account for a replaced copy and never replace a different file of the same name.

package guard

import (
	"errors"
	"io"
	"io/fs"
	"math"
	"os"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

const unboundedArchive int64 = math.MaxInt64

var errArchiveFull = errors.New("security log archive capacity exhausted")

var errNameTaken = errors.New("security log archive holds a different file of that name")

// deliver copies f into the archive folder, which stays open meanwhile: another
// disk at its path gets nothing. copied is false without an error when the
// archive folder is the log folder, which holds f already.
func (r *archiver) deliver(f securitylog.File) (e record, copied bool, err error) {
	root, err := r.own.Open()
	if err != nil {
		return record{}, false, err
	}
	defer func() {
		err = errors.Join(err, root.Close())
		copied = copied && err == nil
	}()
	same, err := securitylog.SameFolder(root.Name(), r.live)
	if err != nil || same {
		return record{}, false, err
	}
	e, err = r.store(f, root)
	if err == nil {
		// A copy in a folder that is no longer the archive does not count.
		err = r.own.Check()
	}
	return e, err == nil, err
}

func (r *archiver) store(f securitylog.File, root *os.Root) (record, error) {
	name := f.Plain() + securitylog.PackedSuffix
	occupied, err := archiveSize(root, name)
	if err != nil {
		return record{}, err
	}
	room := r.room(occupied)
	var e record
	switch {
	case f.Packed && f.Bytes <= room:
		e, err = place(f, root)
	case !f.Packed && room > 0:
		e, err = packInto(f.Path(), root, room)
	default:
		return record{}, errArchiveFull
	}
	// The copy occupies space after rename even if the directory sync failed.
	if e.Archived > 0 {
		r.stored.Add(e.Archived - occupied)
	}
	return e, err
}

// vacant reports whether a copy of the original with SHA-256 digest may be published in root as name: the name is free, or it holds a copy of the same original.
func vacant(root *os.Root, name, digest string) error {
	info, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		// A folder or special file holds the name: the copy cannot be published there, so the rotated file stays in the log folder.
		return errNameTaken
	}
	var r record
	file, err := root.Open(name)
	if err == nil {
		r, err = readHeader(file)
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		return errors.Join(errNameTaken, err)
	}
	if r.Digest != digest {
		return errNameTaken
	}
	return nil
}

func archiveSize(root *os.Root, name string) (int64, error) {
	info, err := root.Lstat(name)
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

// place copies a compressed file into root and returns the description in its header.
func place(f securitylog.File, root *os.Root) (record, error) {
	e, err := header(f.Path())
	if err != nil {
		return record{}, err
	}
	if err := vacant(root, f.Name, e.Digest); err != nil {
		return record{}, err
	}
	temporary := f.Name + ".tmp"
	if err := copyFile(f.Path(), root, temporary); err != nil {
		return record{}, errors.Join(err, root.Remove(temporary))
	}
	if err := securitylog.RenameIn(root, temporary, f.Name); err != nil {
		return record{}, errors.Join(err, root.Remove(temporary))
	}
	e.Archived = f.Bytes
	return e, securitylog.SyncRoot(root)
}

func copyFile(src string, root *os.Root, name string) (err error) {
	// #nosec G304 -- a file in the configured security log folder
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	out, err := root.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}
