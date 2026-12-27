// Eviction (unless refuse): the oldest file is deleted only after a synced
// log.evicted record naming it, its size, SHA-256 and first and last record
// times; the archive is kept within its bound, the log folder within
// logFiles × maxLogBytes and each disk above its free-space threshold, as
// the gateway does.

package guard

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// trim evicts until every bound holds or nothing is left to evict. A listing
// failure, or the eviction failure that ends the pass, is returned so the pass
// prints it; the next pass retries.
func (r *archiver) trim(ctx context.Context) error {
	if err := r.log.checkOwner(); err != nil {
		return err
	}
	var files []securitylog.File
	var listErr error
	active, ok := r.log.written.steady(func() {
		files, listErr = r.listed(ctx)
	})
	if listErr != nil {
		return fmt.Errorf("security log files not listed for eviction yet: %w", listErr)
	}
	if !ok {
		return nil
	}
	_, err := securitylog.Trim(ctx, files, securitylog.Pass{
		Rules: []securitylog.Rule{
			{Reason: "archive_budget", Pick: func(c []securitylog.File, kept func(bool) int64) securitylog.Choice {
				return r.overArchive(c, r.spaceSeen, kept(true))
			}},
			{Reason: "log_budget", Pick: func(c []securitylog.File, kept func(bool) int64) securitylog.Choice {
				return securitylog.Take(securitylog.OldestOver(c, false, logFiles*r.log.limit-active-kept(false)), r.spaceSeen)
			}},
			{Reason: reasonPressure, Pick: func(c []securitylog.File, _ func(bool) int64) securitylog.Choice {
				return r.underPressure(c, r.spaceSeen)
			}},
		},
		Evict: func(picked securitylog.Eviction) error {
			return evictionError(picked.File, r.evict(ctx, picked.File, picked.Reason, picked.Seen))
		},
		Report: reportKept,
	})
	if errors.Is(err, errSettled) {
		return nil // The log has space again, so the picked file stays.
	}
	return err
}

// evictError is a failed eviction that ends the pass; it names the file, so
// the archiver prints "security log file <name> not evicted yet: <cause>".
type evictError struct {
	name string
	err  error
}

func (e evictError) Error() string {
	return "security log file " + e.name + " not evicted yet: " + e.err.Error()
}

func (e evictError) Unwrap() error { return e.err }

// evictionError names f in a failed eviction. An unreadable file's error
// stays as it is: the pass keeps that file and goes on (reportKept).
func evictionError(f securitylog.File, err error) error {
	if err == nil || errors.Is(err, securitylog.ErrUnreadable) {
		return err
	}
	return evictError{name: f.Name, err: err}
}

// reportKept prints a file the pass keeps because it cannot read or delete it.
func reportKept(f securitylog.File, err error) {
	if errors.Is(err, securitylog.ErrUnreadable) {
		fmt.Fprintf(os.Stderr, "security log file %s kept: %v\n", f.Name, err)
	}
}

// overArchive picks the oldest archived file while the archive holds more
// than its bound; kept is the bytes of the archived files that this pass
// keeps, which count against the bound but are never picked.
func (r *archiver) overArchive(files []securitylog.File, seen uint64, kept int64) securitylog.Choice {
	if r.budget <= 0 {
		return securitylog.Choice{}
	}
	return securitylog.Take(securitylog.OldestOver(files, true, r.budget-kept), seen)
}

// underPressure picks the oldest file on a disk below its threshold, or nothing.
// Writes refused for want of space before a deletion ends share one eviction on
// the log disk, whatever its free space reads (a quota or inode limit).
func (r *archiver) underPressure(files []securitylog.File, seen uint64) securitylog.Choice {
	fails := r.log.spaceFails.Load()
	answered := max(seen, r.log.spaceSettled.Load())
	liveDisk, liveErr := securitylog.DiskOf(r.live)
	archiveDisk, archiveErr := securitylog.DiskOf(r.dir)
	shared := liveErr == nil && archiveErr == nil && liveDisk.ID == archiveDisk.ID
	for _, root := range []struct {
		dir  string
		disk securitylog.Space
		err  error
		live bool
	}{
		{r.live, liveDisk, liveErr, true},
		{r.dir, archiveDisk, archiveErr, false},
	} {
		state := r.log.currentHealth()
		same, err := securitylog.SameFolder(root.dir, r.live)
		full := err == nil && same && (state == healthNoSpace || state == healthDown) && fails > answered
		if root.err != nil || !full && !root.disk.Below(r.minFree, 0) {
			continue
		}
		for i, f := range files {
			if shared || f.Archived != root.live {
				if full {
					return securitylog.Take(i, answered+1)
				}
				return securitylog.Take(i, seen)
			}
		}
	}
	return securitylog.Choice{}
}

// reasonPressure is the eviction reason that counts toward disk pressure.
const reasonPressure = "disk_pressure"

// evict records f and deletes it. Its folder stays open from the description to
// the deletion: the file of that name on another disk that takes the archive's
// path is never the one deleted.
func (r *archiver) evict(ctx context.Context, f securitylog.File, reason string, seen uint64) (err error) {
	root, err := r.folder(f)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	// A record of a deletion that cannot follow would come at each pass.
	if err := deletable(f); err != nil {
		return fmt.Errorf("%w: %w", securitylog.ErrUnreadable, err)
	}
	before, err := root.Lstat(f.Name)
	if err != nil {
		return fmt.Errorf("%w: %w", securitylog.ErrUnreadable, err)
	}
	e, err := stored(ctx, root, f)
	if stop := ctx.Err(); stop != nil {
		return stop
	}
	if err != nil {
		return fmt.Errorf("%w: %w", securitylog.ErrUnreadable, err)
	}
	where := targetLive
	if f.Archived {
		// The disk can go while the file is read. Checked before the record,
		// which must not announce a deletion that does not follow.
		if err := r.own.Check(); err != nil {
			return err
		}
		where = targetArchive
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	e.Kind, e.API, e.File, e.Bytes, e.Reason, e.Target = kindEvicted, r.log.api(), f.Plain(), f.Bytes, reason, where
	// Only a pick that answers a refused write raises the count.
	answers := uint64(0)
	if seen > r.spaceSeen {
		answers = seen
	}
	// Not cancelled by a stop: a record the writer already took is written,
	// so the deletion it announces must follow.
	if err := r.log.commitEviction(context.WithoutCancel(ctx), &e, answers); err != nil {
		return err
	}
	now, err := root.Lstat(f.Name)
	if err != nil {
		return err
	}
	// The record names the file as it was read; another one stays.
	if err := securitylog.Unchanged(before, now); err != nil {
		return fmt.Errorf("%w: %w", securitylog.ErrUnreadable, err)
	}
	if err := r.log.checkOwner(); err != nil {
		return err
	}
	if err := root.Remove(f.Name); err != nil {
		return err
	}
	fails := r.log.spaceFails.Load()
	r.spaceSeen = seen
	if answers != 0 {
		r.spaceSeen = max(r.spaceSeen, fails)
	}
	if f.Archived {
		r.stored.Add(-f.Bytes)
	}
	r.evictions.Add(1)
	if reason == reasonPressure {
		r.pressure.Add(1)
	}
	return securitylog.SyncRoot(root)
}

// folder opens the folder of f: the log's own archive, or the log folder.
func (r *archiver) folder(f securitylog.File) (*os.Root, error) {
	if f.Archived {
		return r.own.Open()
	}
	return os.OpenRoot(f.Dir)
}
