// A pipe in the archive at the name of a damaged file: no pass waits for its writer.

package guard

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestPipeInTheArchiveStopsNoPass(t *testing.T) {
	t.Parallel()
	r, _ := owned(t)
	damaged := "orders-security.log.3" + securitylog.PackedSuffix
	plantFile(t, filepath.Join(r.live, damaged), "not gzip")
	const next = "orders-security.log.4"
	writeRotation(t, r.live, next)
	pipe := filepath.Join(r.dir, damaged)
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.pass(t.Context())
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Error("the pass waits for the pipe's writer")
		// A writer lets the pass end.
		writer, err := os.OpenFile(pipe, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Error(err)
		}
		<-done
	}
	if _, err := os.Stat(filepath.Join(r.live, next)); !os.IsNotExist(err) || !r.usable.Load() {
		t.Errorf("the next file: %v, the archive usable %t; want it archived, and usable", err, r.usable.Load())
	}
}
