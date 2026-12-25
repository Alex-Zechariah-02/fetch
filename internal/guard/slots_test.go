// A caller refused for want of a place never makes the count pass its limit,
// which would refuse another caller although a place is free.

package guard

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestRefusedCallersLeaveTheCountAlone(t *testing.T) {
	t.Parallel()
	const limit = 8
	var held atomic.Int64
	held.Store(limit)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200_000 {
				if take(&held, limit) {
					t.Error("a place was given past the limit")
					return
				}
				if n := held.Load(); n != limit {
					t.Errorf("%d places held, want %d", n, limit)
					return
				}
			}
		})
	}
	wg.Wait()
	held.Add(-1)
	if !take(&held, limit) || held.Load() != limit {
		t.Fatalf("the free place was not given: %d held", held.Load())
	}
}
