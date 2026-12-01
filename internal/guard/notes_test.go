// Refusals queued at once never take the queue share kept for admissions.

package guard

import (
	"path/filepath"
	"sync"
	"testing"
)

func TestNotesLeaveTheAdmissionShare(t *testing.T) {
	t.Parallel()
	l := newLog(filepath.Join(t.TempDir(), "orders-security.log"), logSettings(Storage{}))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 64 {
		wg.Go(func() {
			<-start
			for range queueSize / 32 {
				l.note(&record{Kind: "request.refused"})
			}
		})
	}
	close(start)
	wg.Wait()
	if n, room := len(l.queue), queueSize-queueSize/4; n > room {
		t.Fatalf("queued notes = %d, want at most %d", n, room)
	}
}
