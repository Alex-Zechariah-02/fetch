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
	"slices"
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
	wake, done            chan struct{}
	cancel                context.CancelFunc
	spaceSeen             uint64               // the spaceFails count last answered by an eviction; archiver only
	own                   *securitylog.Archive // whether dir is the log's archive; only the archiver claims it
	away                  bool                 // the cause that note reported last was ErrAway; archiver only
	recorded              map[string]*recorded // by name, the files of the log folder that a pass did not finish; archiver only
	failed                error                // why copies into the archive fail, nil while they work; archiver only
	missed                string               // the file whose copy failed last, "" after one that worked; archiver only
	usable                atomic.Bool
	stored, waiting, held atomic.Int64
	free                  atomic.Pointer[freeSpace] // the last disk reading; nil before the first
	evictions, pressure   atomic.Int64
}

func newArchiver(l *securityLog, s Storage) *archiver {
	r := &archiver{log: l, own: archiveOf(l.path, s.Archive), live: filepath.Dir(l.path), dir: s.Archive, budget: s.ArchiveBytes, recorded: map[string]*recorded{}, minFree: float64(s.MinFree) / 100,
		wake: make(chan struct{}, 1), done: make(chan struct{})}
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

// start runs the archiver until ctx ends or stop cancels it.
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

// stop lets the archiver begin no other operation; nil has none. A file half done
// stays as it was and is done at the next start.
func (r *archiver) stop() {
	if r != nil {
		r.cancel()
	}
}

// ended is closed once the archiver changes no more files.
func (r *archiver) ended() <-chan struct{} {
	if r == nil {
		none := make(chan struct{})
		close(none)
		return none
	}
	return r.done
}

// pass archives what waits, then evicts and keeps the reserve. Once ctx ends it
// finishes the file operation under way and begins no other.
func (r *archiver) pass(ctx context.Context) {
	if r.log.checkOwner() != nil {
		return
	}
	r.check(ctx)
	files, err := r.listed(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "security log files not listed yet: %v\n", err)
		return
	}
	r.prune(files)
	if !slices.ContainsFunc(files, func(f securitylog.File) bool { return f.Dir == r.live }) {
		r.works() // no file is left whose copy failed
	}
	for _, f := range files {
		if ctx.Err() != nil || r.log.checkOwner() != nil {
			return
		}
		if f.Dir != r.live {
			continue
		}
		if err := r.archive(ctx, f); err != nil {
			if ctx.Err() != nil {
				return
			}
			r.report(fmt.Errorf("security log files not archived yet, stopped at %s: %w", f.Name, err))
			break
		}
	}
	if !r.log.refuse {
		if err := r.trim(ctx); err != nil && !errors.Is(err, ctx.Err()) {
			r.report(err)
		}
	}
	r.keepReserve(ctx)
	if ctx.Err() != nil {
		return
	}
	if err := r.measure(securitylog.DiskOf); err != nil {
		fmt.Fprintf(os.Stderr, "security log backlog not listed yet: %v\n", err)
		return
	}
}

// report prints why a step of the pass ended early. That the archive is away is
// left to note, which says it once.
func (r *archiver) report(err error) {
	if errors.Is(err, securitylog.ErrAway) {
		r.note(err)
		return
	}
	fmt.Fprintln(os.Stderr, err)
}

// listed returns rotated files from the live folder and, whenever the archive
// is the log's own and can be listed, the archive folder (even when write
// probes fail on a full disk, so eviction can still free space). Any other
// archive falls back to live files without stopping local compression,
// eviction or reserve.
func (r *archiver) listed(ctx context.Context) ([]securitylog.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	files, err := r.whole(ctx, rotatedFiles)
	if stop := ctx.Err(); stop != nil {
		return nil, stop
	}
	if err == nil {
		return files, nil
	}
	live, liveErr := liveFiles(r.log.path)
	if liveErr != nil {
		return nil, liveErr
	}
	r.note(err)
	// An archive that is away stays so until the operator acts: note says it once.
	if !errors.Is(err, securitylog.ErrAway) {
		fmt.Fprintf(os.Stderr, "security log archive %s not listed yet: %v\n", r.dir, err)
	}
	return live, nil
}

// archive gives f its turn and returns an error only when the pass must end.
func (r *archiver) archive(ctx context.Context, f securitylog.File) error {
	p, rests, err := r.begin(f)
	if rests {
		return nil
	}
	if err == nil {
		err = r.attempt(ctx, f, p)
	}
	return r.decide(ctx, f, p, err)
}

// attempt takes f as far as it can go: a copy, its receipt, then the deletion of
// f. No step reads or writes while f cannot be deleted, so a file that somebody
// holds costs no receipt at any start.
func (r *archiver) attempt(ctx context.Context, f securitylog.File, p *recorded) error {
	if err := r.log.checkOwner(); err != nil {
		return err
	}
	if p.state == fileRecorded && r.copied(p) {
		if done, err := r.retry(ctx, f, p); done || err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var e placed
	where := targetLive
	if r.takes(f.Packed) {
		var copied bool
		var err error
		e, copied, err = r.deliver(ctx, f)
		switch {
		case copied:
			where = targetArchive
			r.works()
		case err == nil, errors.Is(err, errArchiveFull), errors.Is(err, errNameTaken) && !f.Packed:
		default:
			return fmt.Errorf("%w: %w", errStore, err)
		}
	}
	if where == targetLive {
		if f.Packed {
			return nil
		}
		if err := deletable(f); err != nil {
			return err
		}
		var err error
		e, err = pack(ctx, f.Path(), r.live, unboundedArchive)
		if err != nil {
			return err
		}
	}
	// The file can have been opened while it was copied.
	if err := securitylog.Deletable(f.Path()); err != nil {
		return fmt.Errorf("%w: %w", errUndeleted, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	e.Kind, e.API, e.File, e.Target = kindArchived, r.log.api(), f.Plain(), where
	// Not cancelled by a stop: a record the writer took must be followed by
	// the deletion; commit bounds the wait itself.
	if err := r.log.commitReceipt(context.WithoutCancel(ctx), e.record); err != nil {
		return fmt.Errorf("%w: %w", errReceipt, err)
	}
	p.state, p.copy, p.stored, p.archived, p.digest = fileRecorded, f.Plain()+securitylog.PackedSuffix, e.file, where == targetArchive, e.Digest
	return r.release(f, p)
}

// room is the most bytes that a copy replacing occupied bytes may take in
// the archive: under refuse what the budget leaves, else any size, because
// eviction makes room. An interrupted pass may already have published the
// copy that occupies the name.
func (r *archiver) room(occupied int64) int64 {
	if !r.log.refuse || r.budget <= 0 {
		return unboundedArchive
	}
	return max(0, r.budget-r.stored.Load()) + occupied
}

// note publishes the archive's health, usable without a cause, and reports
// each change once with its cause. A failing archive that turns out to be away
// is a change: only that cause says what the operator does.
func (r *archiver) note(cause error) bool {
	usable, away := cause == nil, errors.Is(cause, securitylog.ErrAway)
	if r.usable.Swap(usable) == usable && r.away == away {
		return false
	}
	r.away = away
	if usable {
		fmt.Fprintf(os.Stderr, "security log archive folder %s available again\n", r.dir)
	} else {
		fmt.Fprintf(os.Stderr, "security log archive folder %s unavailable; rotated files are compressed in the log folder: %v\n", r.dir, cause)
	}
	return true
}
