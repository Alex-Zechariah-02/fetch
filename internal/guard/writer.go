// The security log's writer goroutine: it takes everything queued into one
// batch, writes the pending loss count and the batch at the logical end,
// syncs, answers each waiting admission, and rotates past the size bound. At a
// stop it goes on with the archiver's records until that has ended, then closes
// the file.

package guard

import (
	"errors"
	"time"
)

// run writes batches in queue order until the closed queue is empty.
func (l *securityLog) run() {
	defer close(l.done)
	batch := make([]entry, 0, queueSize)
	for {
		select {
		case e := <-l.evictCh:
			l.receive(e)
		case first, open := <-l.queue:
			if !open {
				l.flushError = l.finish()
				return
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
}

// receive writes a record of the archiver unless its wait ended first.
func (l *securityLog) receive(e entry) {
	if !e.state.CompareAndSwap(entryQueued, entryTaken) {
		return
	}
	if e.receipt {
		e.done <- l.writeReceipt(e)
	} else {
		e.done <- l.writeEviction(e)
	}
}

// finish ends the writer once no request can send a record: it saves the loss
// count, takes the archiver's records until the archiver has ended, and closes
// the file.
func (l *securityLog) finish() error {
	err := l.saveLoss()
	l.reach(stepArchiver)
	for ended := l.archive.ended(); ended != nil; {
		select {
		case e := <-l.evictCh:
			l.receive(e)
		case <-ended:
			ended = nil
		}
	}
	l.reach(stepRecords)
	if err != nil || l.unsettled() {
		err = l.saveLoss()
	}
	l.reach(stepFile)
	if l.file != nil {
		err = errors.Join(err, l.trim(), l.closeFile(l.file))
		l.file = nil
	}
	return err
}

// saveLoss writes the pending loss count, and brings a log back that failed. It
// does not wait for the pause between two tries: no later write follows.
func (l *securityLog) saveLoss() error {
	if !l.unsettled() {
		return nil
	}
	l.tried = time.Time{}
	return l.write(nil)
}

// unsettled reports a loss count that is not saved or a storage failure that lasts.
// A folder that is full under refuse is no failure: the operator chose that bound.
func (l *securityLog) unsettled() bool {
	state := l.currentHealth()
	return l.lost.Load() > 0 || state == healthDown || state == healthNoSpace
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
