// The archiver's own records: each names a file that is deleted only after the
// record is synced, so they go to the writer past the requests' queue, and use
// room that admissions cannot.

package guard

import (
	"context"
	"errors"
	"time"
)

// receiptRoom is how far receipts may pass the largest active file of a full
// log, which cannot rotate.
const receiptRoom = 64 << 10

// commitEviction writes and syncs a log.evicted record, using the eviction
// reserve when the log is refusing admissions for want of space (noSpace).
// It refuses a record of any other kind, which has no claim on that reserve.
func (l *securityLog) commitEviction(ctx context.Context, r *record, answers uint64) error {
	if r.Kind != kindEvicted {
		return errLogFailed
	}
	return l.submit(ctx, *r, answers)
}

// commitReceipt writes and syncs a log.archived record, also while the log
// folder is full: the original leaves the folder only after the record.
func (l *securityLog) commitReceipt(ctx context.Context, r record) error {
	return l.submit(ctx, r, 0)
}

// submit hands a record of the archiver to the writer, past the queue of the
// requests, and waits until it is synced. The writer takes such records until the
// archiver has ended, also during a stop.
func (l *securityLog) submit(ctx context.Context, r record, answers uint64) error {
	select {
	case <-l.done:
		return errLogFailed
	default:
	}
	done := make(chan error, 1)
	r.Seq, r.Time = l.seq.Add(1), time.Now().UTC()
	e := entry{line: appendRecord(nil, &r), done: done, turn: new(turn), answers: answers, receipt: r.Kind == kindArchived}
	ctx, cancel := context.WithTimeout(ctx, commitWait)
	defer cancel()
	select {
	case l.evictCh <- e:
	case <-ctx.Done():
		return errLogTimeout
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		if e.state.CompareAndSwap(entryQueued, entryWithdrawn) {
			return errLogTimeout
		}
		// The writer owns the record now. Its result decides whether to unlink.
		return <-done
	}
}

// writeEviction writes a single log.evicted record on the writer goroutine.
// Under noSpace it deletes and syncs the eviction reserve first, then writes
// and syncs the record without clearing noSpace.
// A down log's file is replaced first, and the replacement starts with the
// record that names the replaced file.
func (l *securityLog) writeEviction(e entry) error {
	// Recovery runs on this goroutine too, so it cannot settle the failure
	// between this check and the record.
	if e.answers != 0 && e.answers <= l.spaceSettled.Load() {
		return errSettled
	}
	state := l.currentHealth()
	if state == healthFull {
		return errLogFailed
	}
	if state != healthNoSpace && state != healthDown {
		err := l.writeOne(e)
		if err == nil || l.currentHealth() != healthNoSpace {
			return err
		}
	}
	l.releaseEvictReserve()
	if state == healthDown || l.file == nil {
		if err := l.reopen(); err != nil {
			l.astray(err)
			return err
		}
		l.moveHealth(healthDown, healthNoSpace)
	}
	err := l.bound()
	if err == nil {
		err = l.persist(e.line)
	}
	if err != nil {
		if !spaceError(err) {
			return l.fail(err)
		}
		return err
	}
	l.written.Store(l.size)
	return nil
}

// writeOne writes and syncs a record of the archiver. A saved record is a success also
// when no file is left for the next one: after an error the archiver records it again.
func (l *securityLog) writeOne(e entry) error {
	if err := l.write([]entry{e}); !errors.Is(err, errLogSaved) {
		return err
	}
	return nil
}

// writeReceipt writes a log.archived record on the writer goroutine.
func (l *securityLog) writeReceipt(e entry) error {
	if l.currentHealth() != healthFull || l.ready() {
		return l.writeOne(e)
	}
	if l.size+int64(len(e.line)) > overrun*l.limit+receiptRoom {
		return errFolderFull
	}
	if err := l.save(e.line); err != nil {
		if l.astray(err) {
			return err
		}
		// A failed write outranks the full folder, and full leads only to writing.
		l.moveHealth(healthFull, healthWriting)
		return l.fail(err)
	}
	l.written.Store(l.size)
	return nil
}
