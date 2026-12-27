// Archive transfers check room before publication, account for a replaced copy and never replace a different file of the same name.

package guard

import (
	"context"
	"errors"
	"fmt"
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

// errDamaged marks a file whose content is not what it should be.
var errDamaged = errors.New("the file is damaged")

// deliver copies f into the archive folder, which stays open meanwhile: another
// disk at its path gets nothing. copied is false without an error when the
// archive folder is the log folder, which holds f already.
func (r *archiver) deliver(ctx context.Context, f securitylog.File) (e placed, copied bool, err error) {
	root, err := r.own.Open()
	if err != nil {
		return placed{}, false, err
	}
	defer func() {
		err = errors.Join(err, root.Close())
		copied = copied && err == nil
	}()
	same, err := securitylog.SameFolder(root.Name(), r.live)
	if err != nil || same {
		return placed{}, false, err
	}
	e, err = r.store(ctx, f, root)
	if err == nil {
		// A copy in a folder that is no longer the archive does not count.
		err = r.own.Check()
	}
	return e, err == nil, err
}

// placed is what a copy says of its original, and the file that is the copy.
type placed struct {
	record
	file os.FileInfo
}

func (r *archiver) store(ctx context.Context, f securitylog.File, root *os.Root) (placed, error) {
	if err := deletable(f); err != nil {
		return placed{}, err
	}
	name := f.Plain() + securitylog.PackedSuffix
	occupied, err := archiveSize(root, name)
	if err != nil {
		return placed{}, err
	}
	room := r.room(occupied)
	var e placed
	switch {
	case f.Packed && f.Bytes <= room:
		e, err = place(ctx, f, root)
	case !f.Packed && room > 0:
		e, err = packInto(ctx, f.Path(), root, room)
	default:
		return placed{}, errArchiveFull
	}
	// The copy occupies space after rename even if the directory sync failed.
	if e.Archived > 0 {
		r.stored.Add(e.Archived - occupied)
	}
	return e, err
}

// vacant reports whether a copy of the original with SHA-256 digest may be published in root as name: the name is free, or it holds old, a copy of the same original.
func vacant(root *os.Root, name, digest string) (old os.FileInfo, err error) {
	info, err := root.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		// A folder or special file holds the name: the copy cannot be published there, so the rotated file stays in the log folder.
		return nil, errNameTaken
	}
	var r record
	file, old, err := securitylog.OpenIn(root, name)
	if err == nil {
		r, err = readHeader(file)
		err = errors.Join(err, file.Close())
	}
	if err != nil {
		return nil, errors.Join(errNameTaken, err)
	}
	if r.Digest != digest {
		return nil, errNameTaken
	}
	return old, nil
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

// place copies a compressed file into root and returns the description in its
// header, which the copy must match: the bytes under a good header may be damaged.
// When ctx ends before the copy has its name, it leaves none.
func place(ctx context.Context, f securitylog.File, root *os.Root) (placed, error) {
	e, err := header(f.Path())
	if err != nil {
		return placed{}, unreadable(err)
	}
	old, err := vacant(root, f.Name, e.Digest)
	if err != nil {
		return placed{}, err
	}
	out, err := securitylog.Temporary(root, f.Name)
	if err != nil {
		return placed{}, err
	}
	temporary := filepath.Base(out.Name())
	err = copyFile(ctx, f.Path(), out)
	if err == nil {
		err = intact(root, temporary, e)
	}
	if err == nil {
		err = ctx.Err()
	}
	var file os.FileInfo
	if err == nil {
		file, err = publish(root, temporary, f.Name, old)
	}
	if err != nil {
		return placed{}, errors.Join(err, root.Remove(temporary))
	}
	e.Archived = f.Bytes
	return placed{e, file}, securitylog.SyncRoot(root)
}

// publish gives the finished file temporary in root the name name, where it
// replaces old alone.
func publish(root *os.Root, temporary, name string, old os.FileInfo) (os.FileInfo, error) {
	file, err := securitylog.PlaceIn(root, temporary, name, old)
	if errors.Is(err, fs.ErrExist) || errors.Is(err, securitylog.ErrChanged) {
		return nil, fmt.Errorf("%w: %w", errNameTaken, err)
	}
	return file, err
}

// intact returns errDamaged unless the compressed file name in root holds the
// records that r describes.
func intact(root *os.Root, name string, r record) error {
	digest, err := securitylog.Sum(root, name, true, r.Bytes)
	if system(err) {
		return err
	}
	if err != nil {
		return errors.Join(errDamaged, err)
	}
	if digest != r.Digest {
		return errDamaged
	}
	return nil
}

// copyFile writes the content of src to out, synced, and closes out.
func copyFile(ctx context.Context, src string, out *os.File) (err error) {
	defer func() { err = errors.Join(err, out.Close()) }()
	// #nosec G304 -- a file in the configured security log folder
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	if _, err := io.Copy(out, stoppable{ctx, in}); err != nil {
		return err
	}
	return errors.Join(out.Sync(), ctx.Err())
}
