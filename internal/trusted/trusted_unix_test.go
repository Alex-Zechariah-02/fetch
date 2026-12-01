//go:build unix

// A FIFO passed as an operator file is refused before open can block waiting
// for a writer.

package trusted

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadBoundedRefusesFIFO(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "operator")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := ReadBounded(path, 1, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO as an operator file was accepted")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a FIFO as an operator file blocked")
	}
}
