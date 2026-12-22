// The settings a log keeps outside its recovery state survive a reset of
// that state.

package guard

import (
	"path/filepath"
	"testing"
	"time"
)

func TestRecoveryResetKeepsSettings(t *testing.T) {
	t.Parallel()
	l := newLog(filepath.Join(t.TempDir(), "orders-security.log"), logSettings(Storage{Refuse: true}))
	at := time.Now()
	l.lastName = at
	l.trouble = trouble{}
	if !l.refuse || !l.lastName.Equal(at) {
		t.Fatalf("a recovery reset changed the settings: refuse %t, lastName %v", l.refuse, l.lastName)
	}
}
