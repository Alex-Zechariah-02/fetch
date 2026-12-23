// The shared table's FIFO case on Unix: a real FIFO, which the checked
// reader must refuse without waiting for a writer.

//go:build unix

package trusted

import (
	"syscall"
	"testing"
)

func makeFIFO(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
}
