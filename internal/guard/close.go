// Stopping the security log: one shutdown refuses new producers, waits for those
// inside, saves what they left and releases the log's lock. A caller waits for it
// within a bound. The shutdown itself goes on, and keeps the lock, while a request,
// the archiver or the writer can still change a file.

package guard

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// CloseWait bounds a stop from its start. With the 5 s in which the listeners end
// it stays below the 12 s after which demo kills a service, so the service
// reports the error itself.
const CloseWait = 5 * time.Second

// ErrIncomplete marks a stop that did not save, close and release everything within
// its bound.
var ErrIncomplete = errors.New("stop incomplete")

// step is what a stop waits for.
type step int32

const (
	stepRequests step = iota
	stepRecords
	stepArchiver
	stepFile
	stepLock
)

func (s step) String() string {
	switch s {
	case stepRequests:
		return "the requests to end"
	case stepRecords:
		return "the last records to be saved"
	case stepArchiver:
		return "the archiver to end"
	case stepFile:
		return "the file to close"
	case stepLock:
		return "the lock to be released"
	default:
		return "an unknown step"
	}
}

// stopping is the state of a log's one shutdown.
type stopping struct {
	closing  sync.Once
	deadline time.Time // set once, by the first close
	ended    chan struct{}
	settling sync.Mutex      // guards the fields below
	waiting  step            // drain and then the writer move it on
	missed   bool            // a caller waited until the deadline
	refused  map[kind]uint64 // records owed and refused since the start, by kind
	final    error           // set before ended closes
}

// stopError is an incomplete stop: what it still waits for, or how it ended.
type stopError struct {
	path      string
	waiting   step // while ended is false
	ended     bool
	late      bool
	requests  uint64
	refusals  uint64 // counted, and in no summary record yet
	unsaved   int64
	archiving bool
	refused   map[kind]uint64
	cause     error
}

func (e *stopError) Error() string {
	var parts []string
	add := func(when bool, format string, values ...any) {
		if when {
			parts = append(parts, fmt.Sprintf(format, values...))
		}
	}
	add(!e.ended, "not finished within %v, waiting for %s", CloseWait, e.waiting)
	add(e.late, "finished only after %v", CloseWait)
	add(e.requests > 0, "%d requests not ended", e.requests)
	add(e.refusals > 0, "%d refusals not yet in a summary", e.refusals)
	add(e.unsaved > 0, "%d records not confirmed saved", e.unsaved)
	add(e.archiving, "the archiver still works; the next start finishes its file")
	for _, name := range slices.Sorted(maps.Keys(e.refused)) {
		add(true, "%d %s records refused", e.refused[name], name)
	}
	add(e.cause != nil, "%v", e.cause)
	return fmt.Sprintf("security log %s: %v: %s", e.path, ErrIncomplete, strings.Join(parts, "; "))
}

func (e *stopError) Unwrap() []error { return []error{ErrIncomplete, e.cause} }

// close starts the log's shutdown, or joins the one under way, and waits for it
// until the deadline that the first call set. result says how it went.
func (l *securityLog) close() {
	l.closing.Do(func() {
		l.deadline = time.Now().Add(CloseWait)
		go l.drain()
	})
	limit := time.NewTimer(time.Until(l.deadline))
	defer limit.Stop()
	select {
	case <-l.ended:
	case <-limit.C:
		l.settling.Lock()
		l.missed = true
		l.settling.Unlock()
	}
}

// view is what other goroutines than the writer's read of a log that can still be
// opening: its path and its archiver, nil before one runs.
func (l *securityLog) view() (string, *archiver) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.path, l.archive
}

// drain is the shutdown. The archiver ends beside the producers, and the writer
// saves records and receipts until both have ended.
func (l *securityLog) drain() {
	l.producers.close()
	l.mu.Lock()
	l.opening.stopped = true
	api, running := l.api(), l.archive
	l.mu.Unlock()
	running.stop()
	<-l.producers.idle
	l.background.Wait()
	if l.gathered != nil {
		l.gathered.flush(api, func(r *record) bool {
			l.note(r)
			return true
		})
	}
	l.reach(stepRecords)
	l.mu.Lock()
	l.closed = true
	close(l.opening.last)
	close(l.queue)
	l.mu.Unlock()
	<-l.done
	l.reach(stepLock)
	l.settle(errors.Join(l.flushError, l.releaseOwner()))
}

// reach notes which step the shutdown waits for.
func (l *securityLog) reach(next step) {
	l.settling.Lock()
	defer l.settling.Unlock()
	l.waiting = next
}

// settle fixes the final result: nil only when everything was saved, closed and
// released before the deadline.
func (l *securityLog) settle(cause error) {
	l.settling.Lock()
	defer l.settling.Unlock()
	late := l.missed || !time.Now().Before(l.deadline)
	unsaved := l.unsaved()
	if late || unsaved > 0 || len(l.refused) > 0 || cause != nil {
		l.final = &stopError{path: l.path, ended: true, late: late, unsaved: unsaved, refused: maps.Clone(l.refused), cause: cause}
	}
	close(l.ended)
}

// result is the final result of the shutdown, or what is outstanding now.
func (l *securityLog) result() error {
	var refusals uint64
	if l.gathered != nil {
		refusals = l.gathered.total()
	}
	path, running := l.view()
	l.settling.Lock()
	defer l.settling.Unlock()
	select {
	case <-l.ended:
		return l.final
	default:
	}
	e := &stopError{path: path, waiting: l.waiting, requests: l.producers.inside(), refusals: refusals, unsaved: l.unsaved(), refused: maps.Clone(l.refused), cause: l.openError()}
	select {
	case <-running.ended():
	default:
		e.archiving = true
	}
	return e
}

// miss counts a record that the log owed and could not take.
func (l *securityLog) miss(name kind) {
	l.settling.Lock()
	defer l.settling.Unlock()
	if l.refused == nil {
		l.refused = map[kind]uint64{}
	}
	l.refused[name]++
}

// unsaved counts the records queued, in the write under way, or lost and not
// yet written in a loss record.
func (l *securityLog) unsaved() int64 {
	return l.pending.Load() + int64(l.lost.Load()) // #nosec G115 -- a count of records lost in one run
}
