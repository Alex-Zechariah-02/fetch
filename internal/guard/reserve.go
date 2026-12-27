// The security log's reserve files: fixed-size files beside the active
// log that a write which meets a full disk releases to make room, and the
// archiver makes again once the disk has room after the refill pause. The
// reserves type owns both files, their sizes, the budget they were split
// from and the pause; a log without a reserve budget holds none.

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

// reserveFile is one reserve file the writer may release and the archiver
// may make again; released holds when it was last released, for the refill
// pause.
type reserveFile struct {
	path     string
	label    string
	size     int64
	released atomic.Pointer[time.Time]
}

// reserves are the log's reserve files and the settings they share.
type reserves struct {
	general reserveFile
	evict   reserveFile
	budget  int64
	pause   time.Duration
}

// newReserves builds the reserves of the active file at budget, split by
// securitylog.SplitReserve; a budget of 0 or less gives nil.
func newReserves(active string, budget int64, pause time.Duration) *reserves {
	if budget <= 0 {
		return nil
	}
	general, evict := securitylog.SplitReserve(budget)
	return &reserves{
		general: reserveFile{path: reserveName(active), label: "reserve", size: general},
		evict:   reserveFile{path: evictReserveName(active), label: "eviction reserve", size: evict},
		budget:  budget,
		pause:   pause,
	}
}

// roomFor reports whether the disk d has room to make a reserve of size
// bytes: its free space covers twice the reserve budget and stays above
// minFree of the total once the file is written. An unknown total gives
// room.
func (s *reserves) roomFor(d securitylog.Space, size int64, minFree float64) bool {
	if d.Total <= 0 {
		return true
	}
	return d.Free >= 2*s.budget && d.Free-size >= int64(minFree*float64(d.Total))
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
// room for it above the threshold, reporting the sum of both in r.held. When ctx
// ends it leaves an unfinished reserve out.
func (r *archiver) keepReserve(ctx context.Context) {
	s := r.log.reserves
	if s == nil {
		return
	}
	var held int64
	for _, f := range []*reserveFile{&s.general, &s.evict} {
		if f.path == "" || f.size <= 0 {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		if info, err := os.Stat(f.path); err == nil {
			held += info.Size()
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "security log reserve %s not checked: %v\n", f.path, err)
			continue
		}
		if at := f.released.Load(); at != nil && time.Since(*at) < s.pause {
			continue
		}
		d, err := securitylog.DiskOf(r.live)
		if err != nil || !s.roomFor(d, f.size, r.minFree) {
			continue
		}
		if r.log.checkOwner() != nil {
			return
		}
		err = securitylog.MakeReserve(ctx, f.path, f.size)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			reportReserve(err)
			continue
		}
		held += f.size
	}
	r.held.Store(held)
}

// reportReserve prints a reserve file that was not made; the pass retries.
func reportReserve(err error) {
	fmt.Fprintf(os.Stderr, "security log reserve not made yet: %v\n", err)
}

// reportSync prints a reserve's folder sync error, which a release tolerates:
// the file is gone and its refill pause has started.
func reportSync(label string, err error) {
	fmt.Fprintf(os.Stderr, "security log %s folder sync failed: %v\n", label, err)
}

// release starts the refill pause before unlink makes the reserve absent.
func (f *reserveFile) release() bool {
	removed, err := securitylog.RemoveReserve(f.path, &f.released)
	if err != nil && !removed {
		fmt.Fprintf(os.Stderr, "security log %s not released yet: %v\n", f.label, err)
		return false
	}
	if err != nil {
		reportSync(f.label, err)
	}
	return removed
}

// releaseReserve deletes the reserve file so a write that met no space can
// be tried again; only the writer calls it.
func (l *securityLog) releaseReserve() bool {
	if l.reserves == nil || l.checkOwner() != nil {
		return false
	}
	if !l.reserves.general.release() {
		return false
	}
	fmt.Fprintf(os.Stderr, "security log reserve released: the disk is full; the oldest files are evicted to make room\n")
	l.archive.signal()
	return true
}

// releaseEvictReserve deletes the eviction reserve file and syncs its folder
// so an eviction record can be written while the log is in noSpace.
func (l *securityLog) releaseEvictReserve() bool {
	if l.reserves == nil || l.checkOwner() != nil {
		return false
	}
	return l.reserves.evict.release()
}
