// The archiver: one goroutine beside each API's log writer, as the
// gateway runs one. After each rotation, and every archiveCheck, it
// compresses each rotated file of the log folder into the archive folder
// (or, while that fails, into the log folder), records log.archived through
// the writer and only then deletes the original; compressed files left in
// the log folder move once the archive works. It then evicts (evict.go) and
// keeps the reserve file. It never runs on the request path.

package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// archiveCheck is how often the archiver looks without a rotation.
const archiveCheck = 10 * time.Second

// defaultReservePause is how long the reserve is not made again after a
// release, so a disk near full does not release and rewrite it over and over.
const defaultReservePause = time.Minute

type archiver struct {
	log                   *securityLog
	live, dir             string
	budget                int64
	minFree               float64
	reserve               int64
	generalReserve        int64
	evictReserve          int64
	wake, done            chan struct{}
	cancel                context.CancelFunc
	spaceSeen             uint64                    // the spaceFails count last answered by an eviction; archiver only
	released              atomic.Pointer[time.Time] // when the writer last released the general reserve
	evictReleased         atomic.Pointer[time.Time] // when the writer last released the eviction reserve
	pause                 time.Duration             // how long a reserve is not made again after release
	usable                atomic.Bool
	stored, waiting, held atomic.Int64
	free                  atomic.Pointer[freeSpace] // the last disk reading; nil before the first
	evictions, pressure   atomic.Int64
}

func newArchiver(l *securityLog, s Storage, pause time.Duration) *archiver {
	general, evict := securitylog.SplitReserve(s.Reserve)
	r := &archiver{log: l, live: filepath.Dir(l.path), dir: s.Archive, budget: s.ArchiveBytes, minFree: float64(s.MinFree) / 100,
		reserve: s.Reserve, generalReserve: general, evictReserve: evict, pause: pause, wake: make(chan struct{}, 1), done: make(chan struct{})}
	if s.Reserve > 0 {
		l.reservePath = reserveName(l.path)
		l.evictReservePath = evictReserveName(l.path)
	}
	r.usable.Store(true)
	return r
}

// signal wakes the archiver without waiting; nil ignores it.
func (r *archiver) signal() {
	if r == nil {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// start runs the archiver until ctx ends or halt cancels it.
func (r *archiver) start(ctx context.Context) {
	life, cancel := context.WithCancel(ctx)
	r.cancel = cancel
	go r.run(life)
}

func (r *archiver) run(ctx context.Context) {
	defer close(r.done)
	tick := time.NewTicker(archiveCheck)
	defer tick.Stop()
	for {
		r.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-tick.C:
		}
	}
}

// halt stops the archiver and waits for its pass; nil ignores it. A file
// half done stays as it was and is done at the next start.
func (r *archiver) halt() {
	if r == nil {
		return
	}
	r.cancel()
	<-r.done
}

// pass archives what waits, then evicts and keeps the reserve.
func (r *archiver) pass(ctx context.Context) {
	r.note(r.probe())
	files, err := r.listed()
	if err != nil {
		fmt.Fprintf(os.Stderr, "security log files not listed yet: %v\n", err)
		return
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return
		}
		if f.Dir != r.live {
			continue
		}
		if err := r.archive(ctx, f); err != nil {
			fmt.Fprintf(os.Stderr, "security log file %s not archived yet: %v\n", f.Name, err)
			break
		}
	}
	if !r.log.refuse {
		if err := r.trim(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "security log files not listed for eviction yet: %v\n", err)
		}
	}
	r.keepReserve()
	if err := r.measure(securitylog.DiskOf); err != nil {
		fmt.Fprintf(os.Stderr, "security log backlog not listed yet: %v\n", err)
		return
	}
}

// listed returns rotated files from the live folder and, whenever the archive
// folder can be listed, the archive folder (even when write probes fail on a
// full disk, so eviction can still free space). An unreadable archive falls
// back to live files without stopping local compression, eviction or reserve.
func (r *archiver) listed() ([]securitylog.File, error) {
	archive := r.dir
	same, err := sameFolder(archive, r.live)
	if err == nil {
		if same {
			archive = ""
		}
		files, listErr := rotatedFiles(r.log.path, archive)
		if listErr == nil || archive == "" {
			return files, listErr
		}
		err = listErr
	}
	live, liveErr := rotatedFiles(r.log.path, "")
	if liveErr != nil {
		return nil, liveErr
	}
	r.note(false)
	fmt.Fprintf(os.Stderr, "security log archive %s not listed yet: %v\n", archive, err)
	return live, nil
}

// sameFolder reports whether a and b name one folder, also through a link, a junction or another spelling. An identity it cannot read is an error, never a different folder: the archiver would copy a file onto itself and delete the copy.
func sameFolder(a, b string) (bool, error) {
	// Links resolve first: a path such as live/link/.. names the link target's parent, not live.
	a, err := resolveFolder(a)
	if err != nil {
		return false, err
	}
	b, err = resolveFolder(b)
	if err != nil {
		return false, err
	}
	if a == b {
		return true, nil
	}
	ia, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(ia, ib), nil
}

// archive compresses or moves one rotated file of the log folder, records
// it and deletes the original.
func (r *archiver) archive(ctx context.Context, f securitylog.File) error {
	var e record
	var err error
	where := targetLive
	if r.usable.Load() {
		dir, err := resolveFolder(r.dir)
		if err != nil {
			r.note(false)
			return err
		}
		same, err := sameFolder(dir, r.live)
		if err != nil {
			r.note(false)
			return err
		}
		if !same {
			e, err = r.store(f, dir)
			switch {
			case err == nil:
				where = targetArchive
			case errors.Is(err, errNameTaken):
				fmt.Fprintf(os.Stderr, "security log file %s stays in the log folder: %v\n", f.Name, err)
			case !errors.Is(err, errArchiveFull):
				r.note(false)
				return err
			}
		}
	}
	if where == targetLive {
		if f.Packed {
			return nil
		}
		e, err = pack(f.Path(), r.live, unboundedArchive)
		if err != nil {
			return err
		}
	}
	e.Kind, e.API, e.File, e.Target = kindArchived, r.log.api(), f.Plain(), where
	// Not cancelled by halt: a record the writer took must be followed by
	// the deletion; commit bounds the wait itself.
	if err := r.log.commit(context.WithoutCancel(ctx), &e); err != nil {
		return err
	}
	if err := os.Remove(f.Path()); err != nil {
		return err
	}
	return syncDir(r.live)
}

// probe checks the archive folder takes a synced write and can be listed,
// creating it first: files that cannot be listed escape the archive budget.
func (r *archiver) probe() bool {
	// 0700 keeps the archive folder this user's own.
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return false
	}
	if err := r.measureArchive(); err != nil {
		return false
	}
	path := filepath.Join(r.dir, "."+filepath.Base(r.log.path)+".probe")
	// #nosec G304 -- the probe in the configured archive folder
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	_, err = file.Write([]byte{'\n'})
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close(), os.Remove(path)) == nil
}

// note publishes the archive's health and reports each change once.
func (r *archiver) note(usable bool) bool {
	if r.usable.Swap(usable) == usable {
		return false
	}
	state := "unavailable; rotated files are compressed in the log folder"
	if usable {
		state = "available again"
	}
	fmt.Fprintf(os.Stderr, "security log archive folder %s %s\n", r.dir, state)
	return true
}
