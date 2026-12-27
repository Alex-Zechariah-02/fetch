// A protected service reports a security log flush failure when it stops.

package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

func TestServiceRunReportsSecurityLogFlushFailure(t *testing.T) {
	secrets := newSecrets()
	stack := newProtectedStack(t)
	t.Cleanup(stack.orders.close)
	fullLog(t, filepath.Join(stack.dir, guard.LogFile("inventory")))
	s := newService(t, Config{
		Name:       "inventory",
		Keys:       secrets.keys("inventory"),
		Protection: stack.dir,
		Storage:    guard.Storage{Archive: stack.dir, Refuse: true, Reserve: 1},
	})
	// The failed rotation refuses admission and leaves a loss record to flush.
	if w := call(s, http.MethodGet, "/inventory/merchants", "", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("admission with a full log returned %d, want 503", w.Code)
	}
	bound, err := Bind(s, "127.0.0.1:0", "127.0.0.1:0", Ingress{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	started := time.Now()
	if err := Run(ctx, s, bound, secrets.control); !errors.Is(err, guard.ErrIncomplete) {
		t.Fatalf("Run after a failed security log flush returned %v, want %v", err, guard.ErrIncomplete)
	}
	if took := time.Since(started); took >= guard.CloseWait {
		t.Errorf("Run took %v: the stop waited for its bound instead of the failed flush", took)
	}
}

func fullLog(t *testing.T, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	// A final record takes the active log past twice its rotation size.
	_, writeErr := file.WriteAt([]byte{'\n'}, (2*64<<20)-2)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("prepare active log: write %v, close %v", writeErr, closeErr)
	}
	// Seven packed rotations fill the folder budget as distinct single-link files.
	for i := 1; i <= 7; i++ {
		rot, err := os.Create(fmt.Sprintf("%s.%d.gz", path, i))
		if err != nil {
			t.Fatal(err)
		}
		truncErr := rot.Truncate(2 * 64 << 20)
		closeErr := rot.Close()
		if truncErr != nil || closeErr != nil {
			t.Fatalf("prepare rotated log %d: truncate %v, close %v", i, truncErr, closeErr)
		}
	}
}
