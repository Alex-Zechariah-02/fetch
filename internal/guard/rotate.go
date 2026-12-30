// Security log files: opening the active file, rotating it at its size
// bound to a name holding the UTC time (as the gateway names its rotated
// files), and keeping it open when a rotation fails. Rotation deletes
// nothing: the archiver moves, compresses and evicts rotated files.

package guard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// overrun is how many times its bound the active file may reach while
// rotations fail; folderFull keeps that much room free for it.
const overrun = 2

// keepActive handles a failed rotation, such as a rotated file held open on
// Windows or an active file moved away: the batch is already synced, so the
// active path is reopened and the rotation retried at each later write. The
// active file may grow to twice its bound; past that, or when the path cannot
// be reopened, the file is replaced (recover.go). A log that has lost its folder or lock
// looks at neither: its path names another file.
func (l *securityLog) keepActive(err error) error {
	if lost := l.checkOwner(); lost != nil {
		err = errors.Join(lost, err)
	}
	if errors.Is(err, errIdentity) {
		l.recordFailure(err)
		return errLogSaved
	}
	if l.size >= overrun*l.limit {
		l.recordFailure(err)
		return errLogSaved
	}
	// A full folder (refuse) left the active file open; nothing to reopen.
	if errors.Is(err, errFolderFull) {
		return nil
	}
	if _, statErr := os.Lstat(l.path); errors.Is(statErr, fs.ErrNotExist) {
		l.activeInfo = nil
	}
	// Without a file of its own at the path, the log makes a new one there and
	// never goes on in a file that is not its own.
	goOn := l.open
	if l.activeInfo == nil {
		goOn = l.create
	}
	if openErr := goOn(); openErr != nil {
		l.recordFailure(errors.Join(err, openErr))
		return errLogSaved
	}
	if l.moveHealth(healthWriting, healthRotating) {
		Report("security log rotation failed; writing continues to %s and the rotation is retried: %v", l.path, err)
	}
	return nil
}

// open continues the active file at its logical end.
func (l *securityLog) open() error {
	torn, err := l.openActive()
	if err != nil {
		return err
	}
	return l.settleEnd(torn)
}

// openActive opens the active file without a change of its content and finds its
// logical end, past which a zero tail that a stopped process left is overwritten in
// place. torn means that a crash kept part of an unsynced record: with its line ended,
// the fragment stays as evidence and the next record has a line of its own. The first
// open takes the file it finds or creates it private to this user, a later one only
// the file the log had open.
func (l *securityLog) openActive() (torn bool, err error) {
	if err := l.checkOwner(); err != nil {
		return false, err
	}
	flag := os.O_RDWR
	if l.activeInfo == nil {
		flag |= os.O_CREATE
	}
	file, err := l.openFile(l.path, flag, 0o600)
	if err != nil {
		return false, err
	}
	if err := l.accept(file); err != nil {
		return false, errors.Join(err, file.Close())
	}
	info, err := file.Stat()
	if err != nil {
		return false, errors.Join(err, file.Close())
	}
	if l.activeInfo != nil && !os.SameFile(l.activeInfo, info) {
		return false, errors.Join(fmt.Errorf("%s changed before it could be opened again", l.path), file.Close())
	}
	end, err := logicalEnd(file)
	if err != nil {
		return false, errors.Join(err, file.Close())
	}
	torn, err = unterminated(file, end)
	if err != nil {
		return false, errors.Join(err, file.Close())
	}
	os.SameFile(info, info)
	l.file, l.activeInfo, l.size, l.filled = file, info, end, info.Size()
	return torn, nil
}

// rotate closes the full active file under its rotated name and opens a new
// one, then wakes the archiver. Under refuse it first checks the log folder
// has room for another file.
func (l *securityLog) rotate() error {
	if err := l.checkOwner(); err != nil {
		return err
	}
	if l.refuse {
		// A folder that cannot be listed cannot show the bound holds.
		if full, err := l.folderFull(); err != nil || full {
			l.moveHealth(healthWriting, healthRotating)
			return errors.Join(errFolderFull, err)
		}
	}
	err := l.trim()
	if errors.Is(err, errIdentity) {
		return err
	}
	err = errors.Join(err, l.file.Close())
	l.file = nil
	if err != nil {
		return err
	}
	if _, err := l.setAside(); err != nil {
		return err
	}
	if err := l.create(); err != nil {
		return err
	}
	l.archive.signal()
	return nil
}

// create makes the active file, refusing one that is already there, or goes on with the
// file that an earlier attempt could not identify. The file is the log's own before
// anything else can fail, so a later attempt deletes or renames no other file.
func (l *securityLog) create() error {
	if err := l.checkOwner(); err != nil {
		return err
	}
	if l.created == nil {
		file, err := l.openFile(l.path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		l.created = file
	}
	info, err := l.created.Stat()
	if err != nil {
		return err
	}
	file := l.created
	l.created = nil
	os.SameFile(info, info)
	l.activeInfo, l.fresh = info, true
	if err := l.accept(file); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := securitylog.SyncDir(filepath.Dir(l.path)); err != nil {
		return errors.Join(err, file.Close())
	}
	l.file, l.size, l.filled = file, 0, 0
	l.written.Store(0)
	return nil
}

// setAside renames the active file to its rotated name and syncs the
// folder. A name never repeats: its time is later than the last one used,
// and a millisecond later for each name taken in either folder, plain or
// compressed (an evicted file's record would otherwise name two files).
func (l *securityLog) setAside() (string, error) {
	at := time.Now()
	if !at.After(l.lastName) {
		at = l.lastName.Add(time.Millisecond)
	}
	for {
		name := securitylog.RotatedName(l.path, at)
		taken, err := l.taken(filepath.Base(name))
		if err != nil {
			return "", err
		}
		if !taken {
			info, err := os.Lstat(l.path)
			if err != nil {
				return "", err
			}
			if l.activeInfo == nil || !os.SameFile(l.activeInfo, info) {
				return "", fmt.Errorf("%s changed before it could be rotated", l.path)
			}
			err = l.written.rotate(func() error {
				if err := securitylog.Rename(l.path, name); err != nil {
					return err
				}
				l.activeInfo = nil
				l.size, l.filled = 0, 0
				return nil
			})
			if err != nil {
				return "", err
			}
			l.lastName = at
			return filepath.Base(name), securitylog.SyncDir(filepath.Dir(l.path))
		}
		at = at.Add(time.Millisecond)
	}
}

// nameFolders are the folders a rotated name must be free in: the log folder
// and the resolved archive folder. An archive folder that does not resolve
// (missing, a link loop, a file in its path) takes no name.
func (l *securityLog) nameFolders() []string {
	dirs := []string{filepath.Dir(l.path)}
	if l.archive == nil {
		return dirs
	}
	dir, err := resolveFolder(l.archive.dir)
	if err != nil {
		return dirs
	}
	return append(dirs, dir)
}

func (l *securityLog) taken(name string) (bool, error) {
	for _, dir := range l.nameFolders() {
		for _, candidate := range []string{name, name + securitylog.PackedSuffix} {
			_, err := os.Lstat(filepath.Join(dir, candidate))
			if err == nil {
				return true, nil
			}
			// An archive folder this user cannot search, or whose path does not resolve (a link loop), hides its names; vacant keeps a different file there.
			if dir != filepath.Dir(l.path) && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				break
			}
			// A folder that is missing, or is a file, holds no such name.
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
				return false, err
			}
		}
	}
	return false, nil
}
