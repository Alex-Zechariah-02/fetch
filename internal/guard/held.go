// A log whose folder or lock file is not its own any more: another folder at its path,
// or a lock file that was replaced. The log changes nothing in either place. It keeps its
// open file, the batch that the writer had taken and the queue behind it, looks for its
// own folder and lock each second, and then goes on where it was.

package guard

import (
	"errors"
	"time"
)

// absence is what the writer keeps while the log has lost its folder or lock.
type absence struct {
	before  logHealth // the state that the log goes back to
	missing error     // the check that failed
	dirty   bool      // a rollback was cut short: the file can hold bytes past its logical end
	held    []entry   // taken, not in the file, and written first once the log can write
}

// astray reports whether err says that the folder or lock is not the log's own, and
// then moves the log to healthLost.
func (l *securityLog) astray(err error) bool {
	if !errors.Is(err, errIdentity) {
		return false
	}
	from := l.currentHealth()
	if from == healthLost {
		return true
	}
	l.before, l.missing, l.tried = from, err, time.Now()
	// A rotation that moved its file away has none to go on in, and a file whose first
	// sync did not end is in doubt.
	if l.writable() && l.file == nil || from == healthOpening && l.file != nil {
		l.distrust()
		l.before = healthDown
	}
	l.moveHealth(from, healthLost)
	Report("security log %s: requests are refused until it has its own folder and lock again: %v", l.path, err)
	return true
}

// regain takes the log back to the state before the loss once its own folder and lock
// are there again. A file that cannot be cut back to its logical end is replaced.
func (l *securityLog) regain() bool {
	if l.checkOwner() != nil {
		return false
	}
	if l.dirty {
		l.dirty = false
		err := l.rollback(l.file, nil)
		if errors.Is(err, errIdentity) {
			return false
		}
		if err != nil {
			l.distrust()
			l.before = healthDown
		}
	}
	l.moveHealth(healthLost, l.before)
	Report("security log %s has its own folder and lock again", l.path)
	return true
}

// parked reports whether the queue waits: the log has no file that it may write to, or
// a held batch goes first.
func (l *securityLog) parked() bool {
	return l.unopened() || l.currentHealth() == healthLost || l.held != nil
}

// answer ends the writer's care for a batch: each record is saved or refused. A batch
// that the lost folder or lock kept out of the file is held instead, as a copy, because
// run uses its slice again.
func (l *securityLog) answer(batch []entry, err error) {
	if errors.Is(err, errIdentity) {
		l.held = append(l.held, batch...)
		return
	}
	l.pending.Add(-int64(len(batch)))
	l.progress.settle(batch, err == nil || errors.Is(err, errLogSaved))
	for _, e := range batch {
		if e.done != nil {
			e.done <- err
		}
	}
}

// resume writes the held batch once the log can write again.
func (l *securityLog) resume() {
	if l.held == nil || !l.writable() {
		return
	}
	batch := l.held
	l.held = nil
	l.answer(batch, l.write(batch))
}
