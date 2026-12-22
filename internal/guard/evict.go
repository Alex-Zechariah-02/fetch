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
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// trim evicts until every bound holds or nothing is left to evict. A listing
// failure, or the eviction failure that ends the pass, is returned so the pass
// prints it; the next pass retries.
func (r *archiver) trim(ctx context.Context) error {
	rotation := r.log.rotation.Load()
	if rotation%2 != 0 {
		return nil
	}
	files, err := r.listed()
	active := r.log.written.Load()
	if err != nil {
		return fmt.Errorf("security log files not listed for eviction yet: %w", err)
	}
	if r.log.rotation.Load() != rotation {
		return nil
	}
	_, err = securitylog.Trim(ctx, files, securitylog.Pass{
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

// reportKept prints a file the pass keeps because it cannot describe it.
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
// Each write refused for want of space also picks one file on the log disk,
// whatever its free space reads (a quota or inode limit).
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
		same, err := sameFolder(root.dir, r.live)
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

// evict records f, then deletes it.
func (r *archiver) evict(ctx context.Context, f securitylog.File, reason string, seen uint64) error {
	e, err := stored(f)
	if err != nil {
		return fmt.Errorf("%w: %w", securitylog.ErrUnreadable, err)
	}
	where := targetLive
	if f.Archived {
		where = targetArchive
	}
	e.Kind, e.API, e.File, e.Bytes, e.Reason, e.Target = kindEvicted, r.log.api(), f.Plain(), f.Bytes, reason, where
	// Only a pick that answers a refused write raises the count.
	answers := uint64(0)
	if seen > r.spaceSeen {
		answers = seen
	}
	// Not cancelled by halt: a record the writer already took is written,
	// so the deletion it announces must follow.
	if err := r.log.commitEviction(context.WithoutCancel(ctx), &e, answers); err != nil {
		return err
	}
	if err := os.Remove(f.Path()); err != nil {
		return err
	}
	r.spaceSeen = seen
	if f.Archived {
		r.stored.Add(-f.Bytes)
	}
	r.evictions.Add(1)
	if reason == reasonPressure {
		r.pressure.Add(1)
	}
	return syncDir(f.Dir)
}

// reserveName is the reserve file of the active file: <stem>.reserve.
func reserveName(active string) string {
	return strings.TrimSuffix(active, filepath.Ext(active)) + ".reserve"
}

// evictReserveName is the eviction reserve file: <stem>.evict.reserve.
func evictReserveName(active string) string {
	return strings.TrimSuffix(active, filepath.Ext(active)) + ".evict.reserve"
}

// keepReserve makes each reserve file when it is missing and the disk has
// room for it above the threshold, reporting the sum of both in r.held.
func (r *archiver) keepReserve() {
	var held int64
	for _, item := range []struct {
		path     string
		size     int64
		released *atomic.Pointer[time.Time]
	}{
		{r.log.reservePath, r.generalReserve, &r.released},
		{r.log.evictReservePath, r.evictReserve, &r.evictReleased},
	} {
		if item.path == "" || item.size <= 0 {
			continue
		}
		if info, err := os.Stat(item.path); err == nil {
			held += info.Size()
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "security log reserve %s not checked: %v\n", item.path, err)
			continue
		}
		if at := item.released.Load(); at != nil && time.Since(*at) < r.pause {
			continue
		}
		if d, err := securitylog.DiskOf(r.live); err != nil || d.Below(r.minFree, 0) || (d.Total > 0 && d.Free < 2*r.reserve) {
			continue
		}
		if err := securitylog.MakeReserve(item.path, item.size); err != nil {
			fmt.Fprintf(os.Stderr, "security log reserve not made yet: %v\n", err)
			continue
		}
		held += item.size
	}
	r.held.Store(held)
}

// release starts the refill pause before unlink makes the reserve absent.
func release(path string, released *atomic.Pointer[time.Time], label string) bool {
	removed, err := securitylog.RemoveReserve(path, released)
	if err != nil && !removed {
		fmt.Fprintf(os.Stderr, "security log %s not released yet: %v\n", label, err)
		return false
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "security log %s folder sync failed: %v\n", label, err)
	}
	return removed
}

// releaseReserve deletes the reserve file so a write that met no space can
// be tried again; only the writer calls it.
func (l *securityLog) releaseReserve() bool {
	var released *atomic.Pointer[time.Time]
	if l.archive != nil {
		released = &l.archive.released
	}
	if !release(l.reservePath, released, "reserve") {
		return false
	}
	fmt.Fprintf(os.Stderr, "security log reserve released: the disk is full; the oldest files are evicted to make room\n")
	l.archive.signal()
	return true
}

// releaseEvictReserve deletes the eviction reserve file and syncs its folder
// so an eviction record can be written while the log is in noSpace.
func (l *securityLog) releaseEvictReserve() bool {
	var released *atomic.Pointer[time.Time]
	if l.archive != nil {
		released = &l.archive.evictReleased
	}
	return release(l.evictReservePath, released, "eviction reserve")
}
