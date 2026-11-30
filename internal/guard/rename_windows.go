// Durable renames on Windows: MoveFileExW with MOVEFILE_WRITE_THROUGH
// returns only once the rename is on disk, which os.Rename does not ask for.

//go:build windows

package guard

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// longPath is the length from which Windows needs the extended-length prefix
// unless long paths are enabled (os/path_windows.go addExtendedPrefix).
const longPath = 248

// rename renames oldpath to newpath, replacing a file there, and returns once
// the rename is on disk.
func rename(oldpath, newpath string) error {
	if err := move(oldpath, newpath); err != nil {
		return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: err}
	}
	return nil
}

func move(oldpath, newpath string) error {
	from, err := pathname(oldpath)
	if err != nil {
		return err
	}
	to, err := pathname(newpath)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func pathname(path string) (*uint16, error) {
	full, err := extended(path)
	if err != nil {
		return nil, err
	}
	return windows.UTF16PtrFromString(full)
}

// extended gives path the extended-length prefix once it is too long for the
// plain form, as os.Rename does.
func extended(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if len(abs) < longPath || strings.HasPrefix(abs, `\\?\`) {
		return abs, nil
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:], nil
	}
	return `\\?\` + abs, nil
}
