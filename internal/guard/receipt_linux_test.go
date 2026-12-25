// A receipt of a full log on a full disk, which /dev/full plays.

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
	if _, err := os.Stat(l.reserves.general.path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the reserve is still held (%v)", err)
	}
}
