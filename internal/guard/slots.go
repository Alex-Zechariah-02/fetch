// Counted places: requests in flight and queued notes each take one of a fixed
// number and give it back.

package guard

import "sync/atomic"

// take claims one of limit places in held and reports whether one was free.
// held never passes limit, so a refused caller makes no other one see a full count.
func take(held *atomic.Int64, limit int64) bool {
	for n := held.Load(); n < limit; n = held.Load() {
		if held.CompareAndSwap(n, n+1) {
			return true
		}
	}
	return false
}
