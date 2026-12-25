// The security log's writer goroutine: it takes everything queued into one
// batch, writes the pending loss count and the batch at the logical end,
// syncs, answers each waiting admission, and rotates past the size bound.

package guard

import (
	"errors"
	"time"
)

// run writes batches in queue order until close empties the queue.
func (l *securityLog) run() {
	defer close(l.done)
	batch := make([]entry, 0, queueSize)
	for {
		select {
		case e := <-l.evictCh:
			if e.state.CompareAndSwap(entryQueued, entryTaken) {
				if e.receipt {
					e.done <- l.writeReceipt(e)
				} else {
					e.done <- l.writeEviction(e)
				}
			}
		case first, open := <-l.queue:
			if !open {
				goto finish
			}
			batch = l.take(batch[:0], first)
		fill:
			for len(batch) < queueSize {
				select {
				case next, open := <-l.queue:
					if !open {
						break fill
					}
					batch = l.take(batch, next)
				default:
					break fill
				}
			}
			if len(batch) == 0 {
				continue
			}
			err := l.write(batch)
			l.pending.Add(-int64(len(batch)))
			for _, e := range batch {
				if e.done != nil {
					e.done <- err
				}
			}
		}
	}
finish:
	var err error
	if l.lost.Load() > 0 {
		err = l.write(nil)
	}
	if l.file != nil {
		err = errors.Join(err, l.trim(), l.file.Close())
		l.file = nil
	}
	if l.lock != nil {
		err = errors.Join(err, l.lock.Close())
		l.lock = nil
	}
	l.flushError = err
}

// take adds e to batch unless its commit withdrew it, and releases the slot
// of a note.
func (l *securityLog) take(batch []entry, e entry) []entry {
	if e.done == nil {
		l.notes.Add(-1)
	}
	if e.state != nil && !e.state.CompareAndSwap(entryQueued, entryTaken) {
		l.pending.Add(-1)
		return batch
	}
	return append(batch, e)
}

// write adds the pending loss count and batch at the logical end, then
// syncs. A batch the log cannot take (recover.go) is refused, its records
// that nobody waits for counted as lost.
func (l *securityLog) write(batch []entry) error {
	if !l.ready() {
		l.lose(batch)
		return errLogFailed
	}
	lost := l.lost.Load()
	buffer := l.buffer[:0]
	if lost > 0 {
		buffer = appendRecord(buffer, &record{Seq: l.seq.Add(1), Time: time.Now().UTC(), Kind: kindLoss, Lost: lost})
	}
	for _, e := range batch {
		buffer = append(buffer, e.line...)
	}
	// Synced before the admission returns, so an acknowledged request is on disk.
	err := l.persist(buffer)
	if err != nil && spaceError(err) && l.releaseReserve() {
		err = l.persist(buffer)
	}
	if err != nil {
		l.lose(batch)
		return l.fail(err)
	}
	l.lost.Add(-lost)
	// A batch beyond a full queue's size is not kept, so idle memory stays bounded.
	if cap(buffer) <= keptBuffer {
		l.buffer = buffer
	}
	l.written.Store(l.size)
	if l.size >= l.limit {
		if err := l.rotate(); err != nil {
			return l.keepActive(err)
		}
		if l.currentHealth() == healthRotating {
			l.moveHealth(healthRotating, healthWriting)
		}
	}
	return nil
}
