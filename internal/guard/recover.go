// When the log cannot take a batch. A disk without space: the writer first
// deletes the reserve file and writes again (reserve.go); with no reserve
// left the batch is refused and the writer tries again once per retryEvery, also
// without a request. A failed write or sync replaces the active file: after a
// failed sync the system may have dropped written pages, so nothing later
// written to that file proves durable. The suspect file is kept under its
// rotated name, a new file opened, and log.recovered names the suspect file
// and the end of its last synced batch. Under refuse, a full log folder
// refuses batches until files are moved away. No state latches: requests
// are refused only while no record can be stored.

package guard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	tried      time.Time // when the last attempt to write again returned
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
	if l.astray(err) {
		return
	}
	from := l.currentHealth()
	if errors.Is(err, errFolderFull) {
		if l.moveHealth(from, healthFull) {
			Report("security log folder full; admission refused until rotated files are moved away: %v", err)
		}
		return
	}
	to := healthDown
	if spaceError(err) {
		to = healthNoSpace
		if l.reason == "" {
			l.reason, l.since = "storage_space", l.tried
		}
	} else {
		l.distrust()
	}
	if l.moveHealth(from, to) && from != to {
		Report("security log cannot write (%s); admission refused until it can: %v", l.reason, err)
	}
	if to == healthNoSpace {
		l.spaceFails.Add(1)
		l.archive.signal()
	}
}

// distrust makes the active file one that a replacement must follow and name.
func (l *securityLog) distrust() {
	if l.reason != "sync_failed" {
		l.reason, l.since, l.suspectEnd = "sync_failed", l.tried, l.size
	}
}

// pause is how long the timer of the writer waits: until the next attempt is due, or,
// while there is nothing to try, until it looks again.
func (l *securityLog) pause() time.Duration {
	if l.writable() {
		return retryEvery
	}
	return retryEvery - time.Since(l.tried)
}

// ready reports whether the log can take a batch, trying again once retryEvery has
// passed since the last attempt returned: a log without its folder or lock looks for
// them and goes on from there, a log that is not open is opened, a down log replaces its
// file, then any log that was down or out of space writes log.recovered, which must be
// synced first.
func (l *securityLog) ready() bool {
	if l.writable() {
		return true
	}
	if time.Since(l.tried) < retryEvery {
		return false
	}
	defer func() { l.tried = time.Now() }()
	if l.currentHealth() == healthLost && !l.regain() {
		return false
	}
	// An opening checks for itself.
	if !l.unopened() && l.astray(l.checkOwner()) {
		return false
	}
	state := l.currentHealth()
	switch state {
	case healthOpening, healthConflict:
		l.await(l.opening.attempt())
		return l.writable()
	case healthFull:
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
		if state == healthDown {
			if err := l.replace(); err != nil {
				Report("security log file not replaced yet: %v", err)
				return false
			}
		}
		// A rotation that could not open its replacement left no file to write to.
		if state == healthNoSpace && l.file == nil {
			if err := l.reopen(); err != nil {
				Report("security log file not replaced yet: %v", err)
				return false
			}
		}
		if err := l.announce(); err != nil {
			l.recordFailure(err)
			return false
		}
		l.spaceSettled.Store(l.spaceFails.Load())
		l.moveHealth(state, healthWriting)
		Report("security log writing again (%s)", l.reason)
		l.reason, l.since = "", time.Time{}
		// The replaced file waits to be archived. Not before the recovery: an
		// eviction reopens the file too, and would wake its own archiver.
		l.archive.signal()
		return true
	case healthWriting, healthRotating, healthLost, healthFailed: // nothing to try
	}
	return l.writable()
}

// announce writes log.recovered for the outage and saves the loss count with it.
func (l *securityLog) announce() error {
	lost := l.lost.Load()
	r := record{Seq: l.seq.Add(1), Time: time.Now().UTC(), Kind: kindRecovered, Reason: l.reason, File: l.suspect, Offset: l.suspectEnd,
		Lost: lost, DurationMS: float64(time.Since(l.since)) / float64(time.Millisecond)}
	if err := l.persist(appendRecord(nil, &r)); err != nil {
		return err
	}
	l.lost.Add(-lost)
	l.written.Store(l.size)
	if l.reason == "sync_failed" {
		l.recoveries.Add(1)
	}
	l.suspect, l.suspectEnd = "", 0
	return nil
}

// bound starts a replacement file with the log.recovered that names the replaced
// one. The log goes on without space, so the outage has that reason from now on.
func (l *securityLog) bound() error {
	if l.reason != "sync_failed" {
		return nil
	}
	if err := l.announce(); err != nil {
		return err
	}
	l.reason, l.since = "storage_space", time.Now()
	return nil
}

// noteUnlisted reports why a full folder cannot be listed, once until it can.
func (l *securityLog) noteUnlisted(cause error) {
	if !l.unlisted {
		Report("security log folder not listed; admission refused until it can be: %v", cause)
	}
	l.unlisted = true
}

// reopen closes the suspect file and moves it aside (deleting one this
// recovery opened that holds nothing), then opens a new active file.
func (l *securityLog) reopen() error {
	if err := l.checkOwner(); err != nil {
		return err
	}
	if l.file != nil {
		// The file is already suspect; its close error adds nothing.
		_ = l.file.Close()
		l.file = nil
	}
	info, err := os.Lstat(l.path)
	switch {
	case err == nil && l.fresh:
		if l.activeInfo == nil || !os.SameFile(l.activeInfo, info) {
			return fmt.Errorf("%s changed before it could be removed", l.path)
		}
		if err := os.Remove(l.path); err != nil {
			return err
		}
		l.activeInfo = nil
	case err == nil:
		name, err := l.setAside()
		if name != "" && l.suspect == "" {
			l.suspect = name
		}
		if err != nil {
			return err
		}
	case errors.Is(err, fs.ErrNotExist):
		l.activeInfo = nil
	default:
		return err
	}
	return l.create()
}

// create opens a new active file and refuses one that is already there. The
// file is the log's own before anything else can fail, so a later attempt
// deletes or renames no other file.
func (l *securityLog) create() error {
	if err := l.checkOwner(); err != nil {
		return err
	}
	file, err := l.openFile(l.path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	created, err := file.Stat()
	if err != nil {
		return errors.Join(err, file.Close())
	}
	os.SameFile(created, created)
	l.activeInfo, l.fresh = created, true
	if err := l.accept(file); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := securitylog.SyncDir(filepath.Dir(l.path)); err != nil {
		return errors.Join(err, file.Close())
	}
	l.file, l.size, l.filled = file, 0, 0
	l.written.Store(0)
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

// lose counts the records of a refused batch that nobody waits for as lost, and
// names each one that the log owed.
func (l *securityLog) lose(batch []entry) {
	var n uint64
	for _, e := range batch {
		n += e.loss
		if e.owed != "" {
			l.miss(e.owed)
		}
	}
	l.loseNotes(n)
}
