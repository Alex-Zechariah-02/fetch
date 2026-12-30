// Opening the security log: an attempt takes the log's lock, reads what its folder
// holds, opens the active file and only then changes it. openLog makes the first
// attempt and the writer the later ones, one each second, so an API starts without a
// log that it cannot open yet and refuses its requests until it can. Another
// process's log, an unsafe file and a later version's log end the start instead.

package guard

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// opening is what the log knows of its way to the first active file.
type opening struct {
	attempt func() error          // a later attempt; only the writer calls it
	cause   atomic.Pointer[error] // why the last attempt failed, nil once the log is open
	refused chan struct{}         // closed when a later attempt is refused for good
	last    chan struct{}         // closed once a stop lets no more records in
	stopped bool                  // a stop has begun; guarded by mu
}

// openLog opens the log at path, going on at the logical end of its active file or
// making a file private to this user, and starts its writer. The archiver runs until
// ctx ends or a stop, unless cfg names no archive folder. An error is one that no
// later attempt can mend, or another owner; after any other the writer tries again.
func openLog(ctx context.Context, path string, cfg logConfig) (*securityLog, error) {
	l := newLog(path, cfg)
	l.health.Store(int32(healthOpening))
	attempt := func(reading context.Context) error {
		if err := l.begin(reading, cfg); err != nil {
			return err
		}
		l.startArchiver(ctx, cfg.storage)
		return nil
	}
	err := attempt(ctx)
	if errors.Is(err, securitylog.ErrHeld) || final(err) {
		return nil, errors.Join(err, l.releaseOwner())
	}
	// A stop ends ctx first, and the last attempt can still save the queue.
	l.opening.attempt = func() error { return attempt(context.WithoutCancel(ctx)) }
	l.await(err)
	l.tried = time.Now()
	go l.run()
	return l, nil
}

// final reports an error that no later attempt can mend.
func final(err error) bool {
	var schema *schemaError
	return errors.Is(err, securitylog.ErrUnsafe) || errors.As(err, &schema)
}

// begin is one attempt. It reads everything before its first change of the active
// file, so an attempt that fails with an error has changed none. The lock stays the
// log's between attempts.
func (l *securityLog) begin(ctx context.Context, cfg logConfig) error {
	if l.owner == nil {
		if err := l.own(cfg); err != nil {
			return err
		}
	} else if err := l.checkOwner(); err != nil {
		return err
	}
	torn, err := l.survey(ctx, cfg.storage.Archive)
	if err != nil {
		// Another folder at the path refuses nothing for good: it is not the log's own.
		return cmp.Or(l.checkOwner(), err)
	}
	if err := l.settleEnd(torn); err != nil {
		l.recordFailure(err)
		return nil
	}
	l.moveHealth(healthOpening, healthWriting)
	return nil
}

// survey judges the log's schema and opens the active file.
func (l *securityLog) survey(ctx context.Context, archive string) (torn bool, err error) {
	if err := checkSchema(ctx, l.path, archive); err != nil {
		return false, err
	}
	return l.openActive()
}

// own takes the log's lock and the names that follow from its resolved path.
func (l *securityLog) own(cfg logConfig) error {
	owner, err := securitylog.Own(l.path)
	if err != nil {
		return err
	}
	l.owner = owner
	l.mu.Lock()
	l.path = owner.Path()
	l.mu.Unlock()
	l.reserves = newReserves(l.path, cfg.storage.Reserve, cfg.pause)
	l.moveHealth(healthConflict, healthOpening)
	return nil
}

// startArchiver starts the archiver of an open log. A stop that has begun waits for
// none, so the next start archives what is left.
func (l *securityLog) startArchiver(ctx context.Context, s Storage) {
	if s.Archive == "" {
		return
	}
	r := newArchiver(l, s)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.opening.stopped {
		return
	}
	r.start(ctx)
	l.archive = r
}

// await notes how an attempt ended: why the log is not open, told once for each
// cause, and the state in which the writer waits for the next attempt.
func (l *securityLog) await(err error) {
	if err == nil {
		if l.opening.cause.Swap(nil) != nil {
			Report("security log %s is open", l.path)
		}
		return
	}
	known, state := l.openError(), l.currentHealth()
	news := known == nil || known.Error() != err.Error()
	if news {
		l.opening.cause.Store(&err)
	}
	if final(err) {
		l.moveHealth(state, healthFailed)
		close(l.opening.refused)
		return
	}
	if l.astray(err) {
		return
	}
	if news {
		Report("security log %s not open; requests are refused until it is: %v", l.path, err)
	}
	switch {
	case errors.Is(err, securitylog.ErrHeld):
		l.moveHealth(state, healthConflict)
	default:
		l.moveHealth(state, healthOpening)
	}
}

// openError is why the log is not open, nil once it is.
func (l *securityLog) openError() error {
	if cause := l.opening.cause.Load(); cause != nil {
		return *cause
	}
	return nil
}

// settleEnd is the first change of an opened file: it ends a torn line and syncs
// what the file already holds, which a stopped process can have left unsynced. No
// later sync proves a file that failed one, so any failure here replaces the file.
func (l *securityLog) settleEnd(torn bool) error {
	err := securitylog.SyncDir(filepath.Dir(l.path))
	if err == nil && torn {
		Report("security log %s ends inside a record; its line is ended at offset %d", l.path, l.size)
		err = l.persist([]byte("\n"))
	} else if err == nil {
		err = l.syncFile(l.file)
	}
	if err == nil {
		err = l.unmoved()
	}
	if err != nil {
		return syncError{err}
	}
	l.written.Store(l.size)
	return nil
}

// unmoved returns an error unless the active file still has the length that the log
// knows and its name.
func (l *securityLog) unmoved() error {
	info, err := l.file.Stat()
	if err != nil {
		return err
	}
	named, err := os.Lstat(l.path)
	if err != nil {
		return err
	}
	if info.Size() != l.filled || !os.SameFile(info, named) {
		return fmt.Errorf("%s changed while it was opened", l.path)
	}
	return nil
}
