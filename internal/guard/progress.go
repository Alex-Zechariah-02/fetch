// The clock of the log's queue: how long the oldest record that the writer still
// owes has waited without progress. A disk that blocks the writer is seen here,
// because the clock runs outside the writer and waits for no file operation.

package guard

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	entryQueued int32 = iota
	entryTaken
	entryWithdrawn
	entrySettled
)

// turn is the place of an entry in the queue, which its copies share.
type turn struct {
	queued time.Time // when it joined the queue; guarded by progress.mu
	// state settles an admission once: the writer takes it, or a commit
	// whose wait ended withdraws it first, so it is never written.
	state atomic.Int32
}

// progress lists the turns of the queue in its order, up to those of the batch
// that the writer has. The archiver's records are not among them.
type progress struct {
	mu       sync.Mutex // held during no file operation
	turns    []*turn
	advanced time.Time // when a saved batch last held the oldest turn
}

// submit queues e and lists its turn in one step, so both have one order. It
// reports false when the queue is full.
func (p *progress) submit(queue chan<- entry, e entry) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	e.queued = time.Now()
	select {
	case queue <- e:
		p.turns = append(p.turns, e.turn)
		return true
	default:
		return false
	}
}

// settle ends the wait of a batch that the writer has answered. Only a saved batch
// with the oldest turn is progress for the records behind it.
func (p *progress) settle(batch []entry, saved bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune()
	for _, e := range batch {
		e.state.Store(entrySettled)
	}
	if saved && len(p.turns) > 0 && p.turns[0].state.Load() == entrySettled {
		p.advanced = time.Now()
	}
	p.prune()
}

// stalled reports that the oldest record had no progress for commitWait.
func (p *progress) stalled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune()
	if len(p.turns) == 0 {
		return false
	}
	since := p.turns[0].queued
	if p.advanced.After(since) {
		since = p.advanced
	}
	return time.Since(since) >= commitWait
}

// prune drops the turns at the front that wait for nothing any more. Its caller
// holds mu.
func (p *progress) prune() {
	waiting := slices.IndexFunc(p.turns, func(t *turn) bool {
		state := t.state.Load()
		return state != entryWithdrawn && state != entrySettled
	})
	if waiting < 0 {
		waiting = len(p.turns)
	}
	p.turns = slices.Delete(p.turns, 0, waiting)
}
