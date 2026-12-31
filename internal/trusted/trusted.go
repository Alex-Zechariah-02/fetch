// Mode, owner and bounded-read checks for operator files: a trust anchor or
// settings file must not be writable by another local account; a secret must
// not be readable by one either.

package trusted

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
)

// ErrWritable marks a file writable by the group or others.
var ErrWritable = errors.New("the file must not be writable by the group or others (chmod go-w)")

// ErrNotPrivate marks a file whose mode grants access beyond its owner.
var ErrNotPrivate = errors.New("the file must be readable by its owner only (chmod 600)")

// ErrNotRegular marks a path that is not a regular file.
var ErrNotRegular = errors.New("not a regular file")

// Trusted refuses a file that on Unix is writable by the group or others or
// belongs to neither the process user nor root. Windows grants access by
// ACL, which the operator sets.
func Trusted(info os.FileInfo) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if info.Mode().Perm()&0o022 != 0 {
		return ErrWritable
	}
	return owner(info)
}

// Private refuses a file that on Unix any group or other account may read or
// write, or that belongs to neither the process user nor root (chmod 600).
func Private(info os.FileInfo) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	if info.Mode().Perm()&0o077 != 0 {
		return ErrNotPrivate
	}
	return owner(info)
}

// ReadBounded reads at most limit bytes of a regular file at path, applying
// check when not nil, and refuses a longer file.
func ReadBounded(path string, limit int64, check func(os.FileInfo) error) (data []byte, err error) {
	// The bounded read below reads one byte past limit.
	if limit < 0 || limit == math.MaxInt64 {
		return nil, fmt.Errorf("read limit %d is outside 0 to %d", limit, int64(math.MaxInt64-1))
	}
	// Opened first, then checked: a FIFO cannot block the open (openRead).
	file, err := openRead(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: %w", path, ErrNotRegular)
	}
	if check != nil {
		if err := check(info); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	// Refused before any read; the bounded read still stops a file that grows.
	if info.Size() > limit {
		return nil, errors.New(path + " is too large")
	}
	data, err = io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New(path + " is too large")
	}
	return data, nil
}

// Blocks reports whether data holds count PEM blocks. The PEM reader goes past a damaged
// block to the next whole one without a word, so a caller compares what it has read.
func Blocks(data []byte, count int) bool {
	begin := []byte("-----BEGIN ")
	found := bytes.Count(data, append([]byte("\n"), begin...))
	if bytes.HasPrefix(data, begin) {
		found++
	}
	return found == count
}
