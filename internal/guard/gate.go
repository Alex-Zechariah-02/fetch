// The gate that every producer of security log records passes before its first
// record. Entering and closing act on one word, so each producer either entered
// before the gate closed, and the stop waits for it, or is refused.

package guard

import "sync/atomic"

// gateClosed is the closed bit of a gate's word; the other bits count the
// producers inside.
const gateClosed uint64 = 1 << 63

type gate struct {
	word   atomic.Uint64
	closed chan struct{} // closed when the gate closes
	idle   chan struct{} // closed when the gate is closed and nobody is inside
}

func newGate() *gate {
	return &gate{closed: make(chan struct{}), idle: make(chan struct{})}
}

// enter registers a producer, or reports false once the gate is closed. A
// producer that entered leaves after its last record.
func (g *gate) enter() bool {
	for word := g.word.Load(); word&gateClosed == 0; word = g.word.Load() {
		if g.word.CompareAndSwap(word, word+1) {
			return true
		}
	}
	return false
}

func (g *gate) leave() {
	if g.word.Add(^uint64(0)) == gateClosed {
		close(g.idle)
	}
}

// close refuses every later producer. It is called once.
func (g *gate) close() {
	inside := g.word.Or(gateClosed)
	close(g.closed)
	if inside == 0 {
		close(g.idle)
	}
}

// inside counts the producers that have not left.
func (g *gate) inside() uint64 { return g.word.Load() &^ gateClosed }
