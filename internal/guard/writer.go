// The security log's writer goroutine: it takes everything queued into one
// batch, writes the pending loss count and the batch at the logical end,
// syncs, answers each waiting admission, and rotates past the size bound. A timer
// makes the attempts of a log that is not open or cannot write. At a stop it goes on
// with the archiver's records until that has ended, then closes the file.

package guard

import (
	"errors"
	"time"
)

// run writes batches in queue order until the closed queue is empty. The queue of a
// log that is not open or has lost its folder waits for that to end, or for a stop.
func (l *securityLog) run() {
	defer close(l.done)
	retry := time.NewTimer(l.pause())
	defer retry.Stop()
	batch := make([]entry, 0, queueSize)
	last := l.opening.last
	for {
		l.resume()
		queue := l.queue
		if last != nil && l.parked() {
			queue = nil
		}
		select {
		case e := <-l.evictCh:
			l.receive(e)
		case <-retry.C:
			l.ready()
			retry.Reset(l.pause())
		case <-last:
			last = nil
			if l.parked() {
				l.tried = time.Time{}
				l.ready()
			}
		case first, open := <-queue:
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
			l.answer(batch, l.write(batch))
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
// the file. A log that never opened has no file and no archiver.
func (l *securityLog) finish() error {
	if l.unopened() {
		return l.openError()
	}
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
	if l.created != nil {
		err = errors.Join(err, l.created.Close())
		l.created = nil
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
	l.ready()
	l.resume()
	return l.write(nil)
}

// unsettled reports a loss count that is not saved or a storage failure that lasts.
// A folder that is full under refuse is no failure: the operator chose that bound.
func (l *securityLog) unsettled() bool {
	state := l.currentHealth()
	return l.lost.Load() > 0 || state == healthDown || state == healthNoSpace || state == healthLost
}

// take adds e to batch unless its commit withdrew it, and releases the slot
// of a note.
func (l *securityLog) take(batch []entry, e entry) []entry {
	if e.done == nil {
		l.notes.Add(-1)
	}
	if !e.state.CompareAndSwap(entryQueued, entryTaken) {
		l.pending.Add(-1)
		return batch
	}
	return append(batch, e)
}

// write adds the pending loss count and batch at the logical end, then
// syncs. A log that is unavailable refuses the batch and counts its records that
// nobody waits for as lost: the timer of run, not a batch, brings it back. An
// errIdentity refuses nothing: no byte of the batch is in the file, and answer holds it.
func (l *securityLog) write(batch []entry) error {
	if l.currentHealth() == healthLost {
		return l.missing
	}
	if !l.writable() {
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
	if err := l.save(buffer); err != nil {
		if l.astray(err) {
			return err
		}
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
