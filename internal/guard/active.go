// The active file's published size and the rotation marker around it:
// turns is odd while the rename runs, so a reader can tell a mid-rotation
// state and never pairs a listing with a size from another side of it.

package guard

import "sync/atomic"

// activeSize is the byte count of the active log file and the rotation
// epoch around it; only the writer changes it.
type activeSize struct {
	turns atomic.Int64 // odd while a rotation runs
	bytes atomic.Int64
}

// Load returns the bytes in the active file after the last batch.
func (a *activeSize) Load() int64 { return a.bytes.Load() }

// Store sets the bytes in the active file.
func (a *activeSize) Store(n int64) { a.bytes.Store(n) }

// rotate runs move as the rotation: turns odd while it runs, the byte
// count reset when it succeeds, turns even after, and move's error
// returned.
func (a *activeSize) rotate(move func() error) error {
	a.turns.Add(1)
	err := move()
	if err == nil {
		a.bytes.Store(0)
	}
	a.turns.Add(1)
	return err
}

// steady calls list and returns the byte count when no rotation ran during
// it; it gives false without calling list while a rotation runs, and false
// when turns changed across the call.
func (a *activeSize) steady(list func()) (int64, bool) {
	turns := a.turns.Load()
	if turns%2 != 0 {
		return 0, false
	}
	list()
	n := a.bytes.Load()
	if a.turns.Load() != turns {
		return 0, false
	}
	return n, true
}
