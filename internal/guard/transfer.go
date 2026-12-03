// Archive transfers account for a replaced copy and check room before publication.

package guard

import (
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
)

const unboundedArchive int64 = math.MaxInt64

var errArchiveFull = errors.New("security log archive capacity exhausted")

func (r *archiver) store(f logFile) (record, error) {
	name := f.plain() + packedSuffix
	occupied, err := archiveSize(filepath.Join(r.dir, name))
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
	case f.packed && f.bytes <= room:
		e, err = place(f, r.dir)
	case !f.packed && room > 0:
		e, err = pack(f.path(), r.dir, room)
	default:
		return record{}, errArchiveFull
	}
	// The copy occupies space after rename even if the directory sync failed.
	if e.Archived > 0 {
		r.stored.Add(e.Archived - occupied)
	}
	return e, err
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
func place(f logFile, dir string) (record, error) {
	e, err := header(f.path())
	if err != nil {
		return record{}, err
	}
	target := filepath.Join(dir, f.name)
	temporary := target + ".tmp"
	if err := copyFile(f.path(), temporary); err != nil {
		return record{}, errors.Join(err, os.Remove(temporary))
	}
	if err := rename(temporary, target); err != nil {
		return record{}, errors.Join(err, os.Remove(temporary))
	}
	e.Archived = f.bytes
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
