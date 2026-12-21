// A released reserve file never looks missing before its refill pause starts,
// so the archiver cannot make it again at once.

package guard

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestReleaseStampsPauseBeforeReserveGoes(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "orders-security.reserve")
	for round := range 50 {
		if err := securitylog.MakeReserve(path, 4096); err != nil {
			t.Fatal(err)
		}
		var released atomic.Pointer[time.Time]
		seen := make(chan *time.Time, 1)
		go func() {
			for {
				if _, err := os.Stat(path); err != nil {
					seen <- released.Load()
					return
				}
			}
		}()
		if !release(path, &released, "reserve") {
			t.Fatalf("round %d: the reserve was not released", round)
		}
		if at := <-seen; at == nil {
			t.Fatalf("round %d: the reserve was missing before its refill pause started", round)
		}
	}
}
