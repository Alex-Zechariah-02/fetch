//go:build unix

// A FIFO passed as an operator file is opened before it is refused, so a
// writer waiting on the FIFO observes the open.

package trusted

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadBoundedOpensFIFOBeforeRefusing(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "operator")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	writerDone := make(chan error, 1)
	started := make(chan struct{})
	go func() {
		close(started)
		writer, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			err = writer.Close()
		}
		writerDone <- err
	}()
	<-started
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := ReadBounded(path, 1, nil); err == nil {
			t.Fatal("a FIFO as an operator file was accepted")
		}
		select {
		case err := <-writerDone:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
		}
	}
	reader, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-writerDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("the FIFO writer did not finish")
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	t.Fatal("a FIFO as an operator file was refused before it was opened")
}
