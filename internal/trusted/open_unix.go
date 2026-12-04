// Opening an operator file for reading on Unix: without a wait for a writer,
// so a FIFO swapped in before the open fails the regular-file check instead
// of blocking.

//go:build unix

package trusted

import (
	"os"
	"syscall"
)

func openRead(path string) (*os.File, error) {
	// #nosec G304 -- an operator-configured key or settings file
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
