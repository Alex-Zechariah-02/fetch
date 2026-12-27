// Receipts of a full log on a full disk: a regular file that rolls back
// cleanly releases the reserve; /dev/full cannot be truncated, so its failed
// rollback replaces the file and keeps the reserve.

//go:build linux

package guard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestReceiptReleasesTheReserve(t *testing.T) {
	t.Parallel()
	if os.Getenv(childEnv) == "" {
		runChild(t)
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "orders-security.log")
	l := newLog(path, small(Storage{Refuse: true, Reserve: 64 << 10}))
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	seed := make([]byte, overrun*l.limit)
	if _, err := file.WriteAt(seed, 0); err != nil {
		t.Fatal(err)
	}
	l.file, l.size, l.filled = file, int64(len(seed)), int64(len(seed))
	if err := os.WriteFile(l.reserves.general.path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l.moveHealth(healthWriting, healthFull)
	retryLater(l)
	boundWrite(t, file.Fd(), uint32(l.size))
	if err := l.writeReceipt(entry{line: []byte("{}\n"), receipt: true}); err == nil {
		t.Error("a full disk took the receipt")
	}
	if _, err := os.Stat(l.reserves.general.path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the reserve is still held (%v)", err)
	}
}

func TestReceiptRollbackFailureKeepsReserve(t *testing.T) {
	t.Parallel()
	l := newLog(filepath.Join(t.TempDir(), "orders-security.log"), small(Storage{Refuse: true, Reserve: 64 << 10}))
	full, err := os.OpenFile("/dev/full", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := full.Close(); err != nil {
			t.Error(err)
		}
	})
	l.file, l.size, l.filled = full, overrun*l.limit, overrun*l.limit
	if err := os.WriteFile(l.reserves.general.path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l.moveHealth(healthWriting, healthFull)
	retryLater(l)
	if err := l.writeReceipt(entry{line: []byte("{}\n"), receipt: true}); err == nil {
		t.Error("a full disk took the receipt")
	}
	if got := l.currentHealth(); got != healthDown {
		t.Errorf("health after failed rollback = %d, want healthDown (%d)", got, healthDown)
	}
	if _, err := os.Stat(l.reserves.general.path); err != nil {
		t.Errorf("failed rollback released the reserve: %v", err)
	}
}
