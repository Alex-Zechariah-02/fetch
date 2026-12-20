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
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

type eviction struct {
	at   int
	seen uint64
}

// trim evicts until every bound holds or nothing is left to evict; a
// listing failure is returned so the pass reports it.
func (r *archiver) trim(ctx context.Context) error {
	rotation := r.log.rotation.Load()
	if rotation%2 != 0 {
		return nil
	}
	files, err := r.listed()
	active := r.log.written.Load()
	if err != nil {
		return err
	}
	if r.log.rotation.Load() != rotation {
		return nil
	}
	kept := map[string]bool{}
	for _, rule := range []struct {
		reason string
		pick   func([]logFile, uint64) eviction
	}{
		{"archive_budget", func(c []logFile, seen uint64) eviction {
			return r.overArchive(c, seen, keptBytes(files, kept, true))
		}},
		{"log_budget", func(fs []logFile, seen uint64) eviction {
			return eviction{at: oldestOver(fs, false, logFiles*r.log.limit-active-keptBytes(files, kept, false)), seen: seen}
		}},
		{reasonPressure, r.underPressure},
	} {
		for len(files) > 0 && ctx.Err() == nil {
			available := slices.DeleteFunc(slices.Clone(files), func(f logFile) bool { return kept[f.path()] })
			picked := rule.pick(available, r.spaceSeen)
			at := picked.at
			if at < 0 {
				break
			}
			index := slices.IndexFunc(files, func(f logFile) bool { return f.path() == available[at].path() })
			if err := r.evict(ctx, files[index], rule.reason, picked.seen); err != nil {
				if _, ok := errors.AsType[unreadable](err); ok {
					fmt.Fprintf(os.Stderr, "security log file %s kept: %v\n", files[index].name, err)
					kept[files[index].path()] = true
					continue
				}
				fmt.Fprintf(os.Stderr, "security log file %s not evicted yet: %v\n", files[index].name, err)
				return nil
			}
			files = slices.Delete(files, index, index+1)
		}
	}
	return nil
}

// overArchive picks the oldest archived file while the archive holds more
// than its bound; kept is the bytes of the archived files that this pass
// keeps, which count against the bound but are never picked.
func (r *archiver) overArchive(files []logFile, seen uint64, kept int64) eviction {
	if r.budget <= 0 {
		return eviction{at: -1, seen: seen}
	}
	return eviction{at: oldestOver(files, true, r.budget-kept), seen: seen}
}

// underPressure picks the oldest file on a disk below its threshold, or -1.
// Each write refused for want of space also picks one file on the log disk,
// whatever its free space reads (a quota or inode limit).
func (r *archiver) underPressure(files []logFile, seen uint64) eviction {
	fails := r.log.spaceFails.Load()
	liveDisk, liveErr := diskOf(r.live)
	archiveDisk, archiveErr := diskOf(r.dir)
	shared := liveErr == nil && archiveErr == nil && liveDisk.id == archiveDisk.id
	for _, root := range []struct {
		dir  string
		disk disk
		err  error
		live bool
	}{
		{r.live, liveDisk, liveErr, true},
		{r.dir, archiveDisk, archiveErr, false},
	} {
		state := r.log.currentHealth()
		same, err := sameFolder(root.dir, r.live)
		full := err == nil && same && (state == healthNoSpace || state == healthDown) && fails != seen
		if root.err != nil || !full && !root.disk.below(r.minFree) {
			continue
		}
		for i, f := range files {
			if shared || f.archived != root.live {
				if full {
					return eviction{at: i, seen: fails}
				}
				return eviction{at: i, seen: seen}
			}
		}
	}
	return eviction{at: -1, seen: seen}
}

// reasonPressure is the eviction reason that counts toward disk pressure.
const reasonPressure = "disk_pressure"

// evict records f, then deletes it.
func (r *archiver) evict(ctx context.Context, f logFile, reason string, seen uint64) error {
	e, err := stored(f)
	if err != nil {
		return unreadable{err}
	}
	where := targetLive
	if f.archived {
		where = targetArchive
	}
	e.Kind, e.API, e.File, e.Bytes, e.Reason, e.Target = kindEvicted, r.log.api(), f.plain(), f.bytes, reason, where
	// Not cancelled by halt: a record the writer already took is written,
	// so the deletion it announces must follow.
	if err := r.log.commitEviction(context.WithoutCancel(ctx), &e); err != nil {
		return err
	}
	if err := os.Remove(f.path()); err != nil {
		return err
	}
	r.spaceSeen = seen
	if f.archived {
		r.stored.Add(-f.bytes)
	}
	r.evictions.Add(1)
	if reason == reasonPressure {
		r.pressure.Add(1)
	}
	return syncDir(f.dir)
}

// reserveName is the reserve file of the active file: <stem>.reserve.
func reserveName(active string) string {
	return strings.TrimSuffix(active, filepath.Ext(active)) + ".reserve"
}

// evictReserveName is the eviction reserve file: <stem>.evict.reserve.
func evictReserveName(active string) string {
	return strings.TrimSuffix(active, filepath.Ext(active)) + ".evict.reserve"
}

// evictReserveCap is the dedicated eviction reserve taken from the budget;
// at or below 1 MiB the budget is split evenly between both files.
const evictReserveCap = 1 << 20

func reserveSplit(budget int64) (general, evict int64) {
	if budget <= 0 {
		return 0, 0
	}
	if budget <= evictReserveCap {
		evict = budget / 2
		return budget - evict, evict
	}
	return budget - evictReserveCap, evictReserveCap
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
		if d, err := diskOf(r.live); err != nil || d.below(r.minFree) || (d.total > 0 && d.free < 2*r.reserve) {
			continue
		}
		if err := makeReserve(item.path, item.size); err != nil {
			fmt.Fprintf(os.Stderr, "security log reserve not made yet: %v\n", err)
			continue
		}
		held += item.size
	}
	r.held.Store(held)
}

// makeReserve writes size zero bytes to path, synced, through a new temporary
// file, so a partial reserve never counts as one and nothing is truncated in place.
func makeReserve(path string, size int64) error {
	temporary := path + ".tmp"
	if err := os.Remove(temporary); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// #nosec G304 -- a temporary in the configured security log folder
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	for at := int64(0); at < size && err == nil; {
		var n int
		n, err = file.WriteAt(zeros[:min(fillStep, size-at)], at)
		at += int64(n)
	}
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = rename(temporary, path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(temporary))
	}
	return syncDir(filepath.Dir(path))
}

// release starts the refill pause before unlink makes the reserve absent.
func release(path string, released *atomic.Pointer[time.Time], label string) bool {
	if path == "" {
		return false
	}
	var previous *time.Time
	if released != nil {
		now := time.Now()
		previous = released.Swap(&now)
	}
	if err := os.Remove(path); err != nil {
		if released != nil {
			released.Store(previous)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "security log %s not released yet: %v\n", label, err)
		}
		return false
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		fmt.Fprintf(os.Stderr, "security log %s folder sync failed: %v\n", label, err)
	}
	return true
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
