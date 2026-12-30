// What the archiver does with one file of the log folder, and what a failure means.
// The kind of an error cannot tell whose fault it is, so decide asks: what is
// known to be the file's own fault gives the file a state and a rest, and for any
// other error the folders are tested. Only a folder, a disk or the log itself at
// fault ends the pass.

package guard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// fileState is where one file of the log folder is on its way to the archive.
type fileState uint8

const (
	// fileNew has no receipt and no known fault.
	fileNew fileState = iota
	// fileHeld cannot be deleted now, so nothing was copied or recorded.
	fileHeld
	// fileRecorded has its copy and its receipt; only the deletion is left.
	fileRecorded
	// fileTaken finds another file at its name.
	fileTaken
	// fileDamaged does not hold what its header says, or has no whole header.
	fileDamaged
	// fileSpare is damaged, and the archive holds a whole copy.
	fileSpare
	// fileUnread cannot be read now, which says nothing about its content.
	fileUnread
	// fileUnproven is damaged so that nothing proves the whole file of its name in
	// the archive a copy.
	fileUnproven
)

// advice is what the operator reads about a file that stays.
func (s fileState) advice() string {
	switch s {
	case fileHeld:
		return "it cannot be deleted now, so it is archived later"
	case fileRecorded:
		return "it is archived and cannot be deleted yet"
	case fileTaken:
		return "another file has its name; compare the two and move or delete one by hand"
	case fileDamaged:
		return "it is damaged; repair it or delete it by hand"
	case fileUnread:
		return "it cannot be read now, so it is archived later; look for another program that has it open, its permissions and the state of the disk"
	case fileSpare:
		return "it is damaged and the archive holds a whole copy; delete the damaged file by hand"
	case fileUnproven:
		return "it is damaged or cannot be read, and the archive holds a whole file of its name that may differ; repair it, or compare the two and delete it by hand"
	case fileNew:
	}
	return "it could not be archived"
}

var (
	// errUnread marks a file that the system did not let the archiver read.
	errUnread = errors.New("the file cannot be read")
	// errGone marks a file that somebody took away.
	errGone = errors.New("the file is gone")
	// errHeld marks a file that cannot be deleted, before any work on it.
	errHeld = errors.New("the file cannot be deleted")
	// errStore marks a failure while a copy was stored in the archive folder.
	errStore = errors.New("storing in the archive")
	// errReceipt marks a receipt that the log did not take.
	errReceipt = errors.New("recording the archived file")
)

// unreadable wraps err, from reading a file of the log folder: an error of the
// system says nothing about the content.
func unreadable(err error) error {
	if system(err) {
		return fmt.Errorf("%w: %w", errUnread, err)
	}
	return fmt.Errorf("%w: %w", errDamaged, err)
}

// system reports whether err came from the system, as each error of an open file
// does, and not from what the file holds.
func system(err error) bool {
	var failed *fs.PathError
	return errors.As(err, &failed)
}

// deletable returns errHeld with its cause while f cannot be deleted. It reads
// and changes nothing.
func deletable(f securitylog.File) error {
	if err := securitylog.Deletable(f.Path()); err != nil {
		return fmt.Errorf("%w: %w", errHeld, err)
	}
	return nil
}

// decide gives f the state that the end of its turn, err, means, and returns an
// error only when the pass must end.
func (r *archiver) decide(ctx context.Context, f securitylog.File, p *recorded, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case ctx.Err() != nil, errors.Is(err, errReceipt):
		return err
	case errors.Is(err, errGone):
		return nil
	case errors.Is(err, errHeld):
		// The next pass asks again, which costs nothing, so it is said once.
		if p.state == fileNew {
			p.state = fileHeld
			p.report(f, err)
		}
		return nil
	case errors.Is(err, errUndeleted) && !errors.Is(err, securitylog.ErrAway):
	case errors.Is(err, errNameTaken):
		p.state = fileTaken
	case errors.Is(err, errDamaged):
		p.state = r.damaged(f)
	case errors.Is(err, errUnread):
		if p.state = r.damaged(f); p.state == fileDamaged {
			p.state = fileUnread
		}
	default:
		if cause := r.fault(ctx, f, err); cause != nil {
			return cause
		}
	}
	p.rest()
	p.report(f, err)
	return nil
}

func (p *recorded) report(f securitylog.File, cause error) {
	Report("security log file %s stays in the log folder: %s (next try after %v): %v", f.Path(), p.state.advice(), p.wait, cause)
}

// fault returns the fault of a folder or a disk behind err, for which the pass must
// end, or nil when it can go on without f: the folders list and take a write, or
// only copies into the archive fail.
func (r *archiver) fault(ctx context.Context, f securitylog.File, err error) error {
	// The tests of a folder write a file, which another one at its path must not get.
	if lost := r.log.checkOwner(); lost != nil {
		return lost
	}
	storing := errors.Is(err, errStore)
	if errors.Is(err, securitylog.ErrAway) {
		r.note(err)
		return err
	}
	if securitylog.NoSpace(err) {
		if !storing {
			return err
		}
		r.fail(err)
		return nil
	}
	if r.usable.Load() {
		cause := r.probe(ctx)
		if stop := ctx.Err(); stop != nil {
			return stop
		}
		if cause != nil {
			r.note(cause)
			return cause
		}
	}
	root, cause := os.OpenRoot(r.live)
	if cause != nil {
		return cause
	}
	cause = errors.Join(securitylog.Probe(root), root.Close())
	if cause == nil && storing {
		r.miss(f, err)
	}
	return cause
}

// damaged is the state of the damaged file f by what the archive holds under its
// name: a whole file is a copy when the two headers name one original.
func (r *archiver) damaged(f securitylog.File) fileState {
	if !f.Packed || !r.takes(true) {
		return fileDamaged
	}
	root, err := r.own.Open()
	if err != nil {
		return fileDamaged
	}
	held, err := whole(root, f.Name)
	if errors.Join(err, root.Close()) != nil {
		return fileDamaged
	}
	own, err := header(f.Path())
	if err != nil || own.Digest != held.Digest {
		return fileUnproven
	}
	return fileSpare
}

// whole describes the compressed file name in root, which must hold what its
// header says.
func whole(root *os.Root, name string) (record, error) {
	file, _, err := securitylog.OpenIn(root, name)
	if err != nil {
		return record{}, err
	}
	e, err := readHeader(file)
	if err := errors.Join(err, file.Close()); err != nil {
		return record{}, err
	}
	return e, intact(root, name, e)
}
