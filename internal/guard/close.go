// Closing the security log within a bound: a disk that stalls never keeps the
// service from ending, and the error says what is not confirmed saved.

package guard

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	// haltWait and flushWait bound the end of the archiver and of the writer.
	// With the 5 s in which the listeners end they stay below the 12 s after
	// which demo kills a service, so the service reports the error itself.
	haltWait  = 3 * time.Second
	flushWait = 2 * time.Second
)

var errArchiverBusy = fmt.Errorf("security log archiver still busy after %v; the next start finishes its file", haltWait)

// unsavedError reports a writer that the file system still blocks.
type unsavedError struct {
	path    string
	records int64
}

func (e *unsavedError) Error() string {
	return fmt.Sprintf("security log %s not closed within %v: %d records not confirmed saved", e.path, flushWait, e.records)
}

// close alone stops the archiver, and does so first, because the record of an
// eviction under way needs the writer. It then stops queueing and waits until
// everything queued is written and the file closed. A writer that the file
// system blocks cannot be interrupted: past flushWait it keeps the file, and
// closeError counts what it has not saved.
func (l *securityLog) close() {
	var busy error
	if !l.archive.halt(haltWait) {
		busy = errArchiverBusy
	}
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		close(l.queue)
	}
	l.mu.Unlock()
	flush, cancel := context.WithTimeout(context.Background(), flushWait)
	defer cancel()
	select {
	case <-l.done:
		var ownerErr error
		if l.archive.closed() {
			ownerErr = l.releaseOwner()
		} else {
			if busy == nil {
				busy = errArchiverBusy
			}
			l.scheduleRelease()
		}
		l.closeError = errors.Join(busy, l.flushError, ownerErr)
	case <-flush.Done():
		l.scheduleRelease()
		l.closeError = errors.Join(busy, &unsavedError{path: l.path, records: l.unsaved()})
	}
}

// unsaved counts the records queued, in the write under way, or lost and not
// yet written in a loss record.
func (l *securityLog) unsaved() int64 {
	return l.pending.Load() + int64(l.lost.Load()) // #nosec G115 -- a count of records lost in one run
}
