// Writing the active security log file: zero-filling ahead of the writer,
// writing in place at the logical end, and trimming the zero tail at rotation
// and close.
//
// On ext4 an append changes the file's size and allocation, so every sync
// commits the journal. Writing into blocks already zero-filled and synced
// changes neither, so fdatasync flushes only the data (the technique of
// PostgreSQL's wal_init_zero, as the gateway's audit log uses it). The file
// is filled in steps of fillStep, so the zero tail stays within one step.

package guard

import (
	"bytes"
	"errors"
	"io"
	"os"
	"runtime"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

const fillStep = 1 << 20

// A zero-filled file showed no gain on NTFS.
const prefill = runtime.GOOS == "linux"

// zeros is written at every fill step and never written to, so its pages
// stay the shared zero page.
var zeros [fillStep]byte

// activeFile is the part of *os.File that writing, zero-filling and rollback use.
type activeFile interface {
	WriteAt([]byte, int64) (int, error)
	Truncate(int64) error
	Sync() error
	Stat() (os.FileInfo, error)
}

// persist writes data at the logical end and syncs it, without the general
// reserve.
func (l *securityLog) persist(data []byte) error {
	if err := l.checkOwner(); err != nil {
		return err
	}
	return l.place(l.file, data, l.fills())
}

// save is persist for an ordinary record: it releases the general reserve once
// the exact write has no space.
func (l *securityLog) save(data []byte) error {
	if err := l.checkOwner(); err != nil {
		return err
	}
	return l.saveTo(l.file, data, l.fills())
}

// fills reports whether a write may zero-fill ahead: not on a full disk.
func (l *securityLog) fills() bool {
	return prefill && l.currentHealth() != healthNoSpace
}

func (l *securityLog) saveTo(file activeFile, data []byte, fill bool) error {
	err := l.place(file, data, fill)
	if err != nil && spaceError(err) && l.releaseReserve() {
		return l.exact(file, data)
	}
	return err
}

// place writes data at the logical end. Without room for the zero-fill, or for
// a write into an unused zero tail, it rolls back and writes the exact size.
func (l *securityLog) place(file activeFile, data []byte, fill bool) error {
	if fill {
		err := l.zeroFill(file, l.size+int64(len(data)))
		if err != nil && spaceError(err) {
			err = l.rollback(file, err)
		}
		if err != nil {
			return err
		}
	}
	tail := l.filled > l.size
	err := l.exact(file, data)
	if err != nil && spaceError(err) && tail {
		return l.exact(file, data)
	}
	return err
}

// exact writes data without zero-fill and advances the logical end only after
// sync. A partial write on a full disk must leave no suffix that a shorter
// recovery record could expose, so a space failure rolls back.
func (l *securityLog) exact(file activeFile, data []byte) error {
	if _, err := file.WriteAt(data, l.size); err != nil {
		if spaceError(err) {
			if failed := l.rollback(file, err); failed != nil {
				return failed
			}
		}
		return err
	}
	if err := l.syncFile(l.file); err != nil {
		return syncError{err}
	}
	l.size += int64(len(data))
	l.filled = max(l.filled, l.size)
	l.fresh = false
	return nil
}

// rollback cuts file back to its last committed byte and syncs the cut. Its
// failure is a syncError, so the caller replaces the file. Without the log's lock the
// next owner may have records there, so the cut waits until the lock is back.
func (l *securityLog) rollback(file activeFile, cause error) error {
	if err := l.checkOwner(); err != nil {
		l.dirty = true
		return err
	}
	if err := file.Truncate(l.size); err != nil {
		return syncError{errors.Join(cause, err)}
	}
	if err := file.Sync(); err != nil {
		return syncError{errors.Join(cause, err)}
	}
	l.filled = l.size
	return nil
}

// syncActive flushes the active file: fdatasync for a zero-filled file, whose
// record writes change no size, else fsync, as an append needs.
func syncActive(file *os.File) error {
	if prefill {
		return securitylog.SyncData(file)
	}
	return file.Sync()
}

// zeroFill fills file with zeros up to the fillStep boundary past need, but not
// past the rotation size unless need is, and syncs the zeros.
func (l *securityLog) zeroFill(file activeFile, need int64) error {
	if need <= l.filled {
		return nil
	}
	target := min((need+fillStep-1)/fillStep*fillStep, max(l.limit, need))
	for at := l.filled; at < target; {
		n, err := file.WriteAt(zeros[:min(int64(fillStep), target-at)], at)
		if err != nil {
			return l.measured(file, err)
		}
		at += int64(n)
	}
	if err := file.Sync(); err != nil {
		return l.measured(file, syncError{err})
	}
	l.filled = target
	return nil
}

// measured raises l.filled to the file's size, so the trim cuts every byte a
// failed write left (WriteAt does not count its last partial write).
func (l *securityLog) measured(file activeFile, err error) error {
	info, statErr := file.Stat()
	if statErr != nil {
		return syncError{errors.Join(err, statErr)}
	}
	l.filled = max(l.filled, info.Size())
	return err
}

// trim truncates the active file to its logical end and syncs the new size,
// so a rotated or closed file holds no zero tail. Past that end of a log that
// lost its lock the next owner has its records.
func (l *securityLog) trim() error {
	if l.filled <= l.size {
		return nil
	}
	if err := l.checkOwner(); err != nil {
		return err
	}
	if err := l.file.Truncate(l.size); err != nil {
		return err
	}
	l.filled = l.size
	return l.file.Sync()
}

// logicalEnd is the offset just past the last non-zero byte of file: its
// size, less a zero tail a stopped process left unfilled.
func logicalEnd(file *os.File) (int64, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	return logicalEndAt(file, info.Size())
}

// unterminated reports whether the content of r, which ends at end, stops
// inside a record: its last byte is not a newline.
func unterminated(r io.ReaderAt, end int64) (bool, error) {
	if end == 0 {
		return false, nil
	}
	last := make([]byte, 1)
	if _, err := r.ReadAt(last, end-1); err != nil {
		return false, err
	}
	return last[0] != '\n', nil
}

func logicalEndAt(r io.ReaderAt, end int64) (int64, error) {
	window := make([]byte, min(end, fillStep))
	for end > 0 {
		base := max(end-int64(len(window)), 0)
		chunk := window[:end-base]
		n, err := r.ReadAt(chunk, base)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if n < len(chunk) {
			return 0, io.ErrUnexpectedEOF
		}
		if kept := len(bytes.TrimRight(chunk, "\x00")); kept > 0 {
			return base + int64(kept), nil
		}
		end = base
	}
	return 0, nil
}
