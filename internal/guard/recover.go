// When the log cannot take a batch. A disk without space: the writer first
// deletes the reserve file and writes again (reserve.go); with no reserve
// left the batch is refused and the write tried again at most once per
// retryEvery. A failed write or sync replaces the active file: after a
// failed sync the system may have dropped written pages, so nothing later
// written to that file proves durable. The suspect file is kept under its
// rotated name, a new file opened, and log.recovered names the suspect file
// and the end of its last synced batch. Under refuse, a full log folder
// refuses batches until files are moved away. No state latches: requests
// are refused only while no record can be stored.

package guard

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

const (
	// retryEvery bounds how often a log that cannot write tries again: often
	// enough that admission resumes within a second.
	retryEvery = time.Second
	// slowSave is the save wait counted as slow: a twentieth of commitWait.
	slowSave = commitWait / 20
)

var errFolderFull = errors.New("security log folder full; move rotated files away (refuse mode)")

// trouble is the writer's recovery state; only the writer uses it.
type trouble struct {
	reason     string    // why the log went down: sync_failed or storage_space
	since      time.Time // when it went down
	tried      time.Time // the last attempt to write again
	suspect    string    // the replaced file's rotated name
	suspectEnd int64     // the end of its last synced batch
	unlisted   bool      // the last listing of a full folder failed, and its cause is printed
	fresh      bool      // the active file was opened by a recovery and holds nothing synced
}

// fail refuses the batch whose write failed with err: for want of space the
// log waits for space, any other failure replaces the active file.
func (l *securityLog) fail(err error) error {
	l.recordFailure(err)
	return errLogFailed
}

// recordFailure records the write failure err and reports the health change.
func (l *securityLog) recordFailure(err error) {
	l.tried = time.Now()
	from := l.currentHealth()
	if errors.Is(err, errFolderFull) {
		if l.moveHealth(from, healthFull) {
			fmt.Fprintf(os.Stderr, "security log folder full; admission refused until rotated files are moved away: %v\n", err)
		}
		return
	}
	to := healthDown
	if spaceError(err) {
		to = healthNoSpace
		if l.reason == "" {
			l.reason, l.since = "storage_space", l.tried
		}
	} else if l.reason != "sync_failed" {
		l.reason, l.since = "sync_failed", l.tried
		l.suspectEnd = l.size
	}
	if l.moveHealth(from, to) && from != to {
		fmt.Fprintf(os.Stderr, "security log cannot write (%s); admission refused until it can: %v\n", l.reason, err)
	}
	if to == healthNoSpace {
		l.spaceFails.Add(1)
		l.archive.signal()
	}
}

// ready reports whether the log can take a batch, trying again at most once
// per retryEvery: a down log replaces its file, then any log that was down
// or out of space writes log.recovered, which must be synced first.
func (l *securityLog) ready() bool {
	state := l.currentHealth()
	switch state {
	case healthWriting, healthRotating:
		return true
	case healthFull:
		if time.Since(l.tried) < retryEvery {
			return false
		}
		l.tried = time.Now()
		full, err := l.folderFull()
		if err != nil {
			l.noteUnlisted(err)
			return false
		}
		l.unlisted = false
		if full {
			return false
		}
		l.moveHealth(healthFull, healthWriting)
		return true
	case healthDown, healthNoSpace:
		if time.Since(l.tried) < retryEvery {
			return false
		}
		l.tried = time.Now()
		if state == healthDown {
			if err := l.replace(); err != nil {
				fmt.Fprintf(os.Stderr, "security log file not replaced yet: %v\n", err)
				return false
			}
		}
		// A rotation that could not open its replacement left no file to write to.
		if state == healthNoSpace && l.file == nil {
			if err := l.reopen(); err != nil {
				fmt.Fprintf(os.Stderr, "security log file not replaced yet: %v\n", err)
				return false
			}
		}
		lost := l.lost.Load()
		r := record{Seq: l.seq.Add(1), Time: time.Now().UTC(), Kind: kindRecovered, Reason: l.reason, File: l.suspect, Offset: l.suspectEnd,
			Lost: lost, DurationMS: float64(time.Since(l.since)) / float64(time.Millisecond)}
		if err := l.persist(appendRecord(nil, &r)); err != nil {
			l.recordFailure(err)
			return false
		}
		l.lost.Add(-lost)
		l.written.Store(l.size)
		l.spaceSettled.Store(l.spaceFails.Load())
		if l.moveHealth(state, healthWriting) && l.reason == "sync_failed" {
			l.recoveries.Add(1)
		}
		fmt.Fprintf(os.Stderr, "security log writing again (%s)\n", l.reason)
		l.reason, l.suspect, l.suspectEnd = "", "", 0
		l.since = time.Time{}
		return true
	default:
		return false
	}
}

// noteUnlisted reports why a full folder cannot be listed, once until it can.
func (l *securityLog) noteUnlisted(cause error) {
	if !l.unlisted {
		fmt.Fprintf(os.Stderr, "security log folder not listed; admission refused until it can be: %v\n", cause)
	}
	l.unlisted = true
}

// reopen closes the suspect file and moves it aside (deleting one this
// recovery opened that holds nothing), then opens a new active file.
func (l *securityLog) reopen() error {
	if l.file != nil {
		// The file is already suspect; its close error adds nothing.
		_ = l.file.Close()
		l.file = nil
	}
	_, err := os.Lstat(l.path)
	switch {
	case err == nil && l.fresh:
		if err := os.Remove(l.path); err != nil {
			return err
		}
	case err == nil:
		name, err := l.setAside()
		if name != "" && l.suspect == "" {
			l.suspect = name
		}
		if err != nil {
			return err
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	file, err := l.openFile(l.path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	l.fresh = true
	if err := securitylog.SyncDir(filepath.Dir(l.path)); err != nil {
		return errors.Join(err, file.Close())
	}
	l.file, l.size, l.filled = file, 0, 0
	l.written.Store(0)
	l.archive.signal()
	return nil
}

// replace opens the replacement active file. When the disk has no space
// for it, the general reserve is released and the open tried once more; a
// space failure that remains is counted and wakes the archiver, so
// eviction can free space while the log is down.
func (l *securityLog) replace() error {
	err := l.reopen()
	if err != nil && spaceError(err) && l.releaseReserve() {
		err = l.reopen()
	}
	if err != nil && spaceError(err) {
		l.spaceFails.Add(1)
		l.archive.signal()
	}
	return err
}

// lose counts the records of a refused batch nobody waits for as lost.
func (l *securityLog) lose(batch []entry) {
	var n uint64
	for _, e := range batch {
		n += e.loss
	}
	l.loseNotes(n)
}

// commitEviction writes and syncs a log.evicted record, using the eviction
// reserve when the log is refusing admissions for want of space (noSpace).
// It refuses a record of any other kind, which has no claim on that reserve.
func (l *securityLog) commitEviction(ctx context.Context, r *record, answers uint64) error {
	if r.Kind != kindEvicted {
		return errLogFailed
	}
	done := make(chan error, 1)
	l.mu.RLock()
	if l.closed {
		l.mu.RUnlock()
		return errLogFailed
	}
	r.Seq, r.Time = l.seq.Add(1), time.Now().UTC()
	l.mu.RUnlock()
	e := entry{line: appendRecord(nil, r), done: done, state: new(atomic.Int32), answers: answers}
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
// A down log's file is replaced first so the record lands in the replacement.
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
		err := l.write([]entry{e})
		if err == nil || l.currentHealth() != healthNoSpace {
			return err
		}
	}
	l.releaseEvictReserve()
	if state == healthDown || l.file == nil {
		if err := l.reopen(); err != nil {
			return err
		}
		l.moveHealth(healthDown, healthNoSpace)
	}
	if err := l.persist(e.line); err != nil {
		if !spaceError(err) {
			return l.fail(err)
		}
		return err
	}
	l.written.Store(l.size)
	return nil
}
