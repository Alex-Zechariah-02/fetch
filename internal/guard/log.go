// The API's security log: JSON Lines files, rotated at a size bound and
// written by one goroutine in batches, each batch synced to disk. Each
// request encodes its own line, and the writer takes everything queued into
// one batch, so its work per record is a copy and it keeps up while many
// requests share the CPU. An admission waits for its batch's sync before the
// handler runs; refusals and outcomes are queued without waiting and, when
// they cannot be, counted and written as a loss record.

package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

const (
	// queueSize is the gateway's audit queue at its default in-flight limit
	// (4 × 1,024); past it refusals are counted in a loss record, never
	// waited for. The writer drains up to the whole queue per sync, so one
	// slow turn of the writer is caught up in the next batch.
	queueSize = 4096
	// commitWait bounds an admission's wait for its sync (the gateway's
	// default audit wait).
	commitWait = 2 * time.Second
	// maxPath bounds a log line; every Fetch API path is far shorter.
	maxPath = 512
	// maxMethod is longer than any registered HTTP method; Go accepts any
	// token up to its 1 MiB header limit.
	maxMethod = 32
	// maxLogBytes and logFiles bound the log as the gateway's defaults bound
	// its own (gateway.audit_max_bytes, gateway.audit_max_files), so both
	// protected setups keep the same history.
	maxLogBytes = 64 << 20
	logFiles    = 8
	// keptBuffer is the batch memory the writer keeps between batches: a
	// drained queue of queueSize lines of about 320 bytes fits, so a busy log
	// reuses one buffer instead of allocating one per batch.
	keptBuffer = queueSize * 512
	// noteRoom is the queue share notes may hold; the rest is kept for admissions.
	noteRoom = queueSize - queueSize/4
)

type entry struct {
	line []byte     // the record as one JSON line, encoded by its request
	done chan error // nil when nobody waits
	// state settles an admission once: the writer takes it, or a commit
	// whose wait ended withdraws it first, so it is never written.
	state *atomic.Int32
	loss  uint64
	owed  kind // the kind of a record whose loss makes the stop incomplete, else empty
	// answers is the refused write an eviction answers, counted as
	// spaceFails; 0 for an eviction over a budget or for free space.
	answers uint64
	receipt bool // the record of an archived file (receipt.go)
}

const (
	entryQueued int32 = iota
	entryTaken
	entryWithdrawn
)

var (
	errLogFailed = errors.New("security log unavailable")
	// errLogTimeout is commit's error when its wait ended first; the
	// admission was withdrawn, or is written and superseded by the refusal.
	errLogTimeout = fmt.Errorf("%w: wait timed out", errLogFailed)
	// errLogTaken is errLogTimeout for a record that the writer already had.
	errLogTaken = fmt.Errorf("%w with the record in the writer", errLogTimeout)
	// errLogSaved refuses a batch that is saved, because no file is left for the next.
	errLogSaved = fmt.Errorf("%w after the record was saved", errLogFailed)
	// errSettled refuses an eviction for a write failure that the log has
	// recovered from since the file was picked.
	errSettled = errors.New("the log recovered before the eviction")
)

// securityLog owns its file: only run writes, rotates or closes it.
type securityLog struct {
	path       string
	file       *os.File
	activeInfo os.FileInfo        // identity of the active file, nil while the log has none
	owner      *securitylog.Owner // held from openLog until writer and archiver have returned
	producers  *gate              // every producer of records enters it first
	background sync.WaitGroup     // the goroutines among the producers
	gathered   *summary           // the refusals that the shutdown puts in a last summary; nil without a guard
	size       int64              // bytes of records in the active file: its logical end
	// filled is the file's size on disk: past size it is a synced zero tail.
	filled     int64
	limit      int64 // rotation size, maxLogBytes
	openFile   func(string, int, os.FileMode) (*os.File, error)
	syncFile   func(*os.File) error
	closeFile  func(*os.File) error
	queue      chan entry
	evictCh    chan entry
	buffer     []byte // the last batch's memory, reused; only run uses it
	seq        atomic.Uint64
	lost       atomic.Uint64 // not yet written in a loss record
	dropped    atomic.Uint64 // every record lost since start, for the control listener
	written    activeSize    // bytes in the active file after the last batch
	health     atomic.Int32  // logHealth state; only moveHealth writes it (health.go)
	trouble                  // the writer's recovery state
	refuse     bool          // never delete; a full folder refuses records
	lastName   time.Time     // the time in the last rotated name, which only rises
	archive    *archiver
	reserves   *reserves
	slow       atomic.Int64 // saves that waited longer than slowSave
	recoveries atomic.Int64 // active files replaced after a failed write
	mu         sync.RWMutex // orders queueing against close
	closed     bool
	done       chan struct{}
	// flushError is what the writer could not save or close, set before done closes.
	flushError error
	stopping
	// pending counts the records queued and not yet answered by a write.
	pending atomic.Int64

	// spaceFails counts writes refused for want of space; the archiver evicts
	// one file on the log disk for each.
	spaceFails atomic.Uint64
	// spaceSettled is the spaceFails count when writing last resumed; those
	// failures need no eviction.
	spaceSettled atomic.Uint64
	// notes counts queued entries nobody waits for; enqueue claims a slot
	// before sending and take releases it, so they never pass noteRoom.
	notes atomic.Int64
}

// logConfig is what a securityLog is built from. Production opens a log with
// openStored, which takes only the storage; tests alone vary the other fields.
type logConfig struct {
	storage   Storage
	limit     int64         // the rotation size
	pause     time.Duration // the archiver's reserve pause
	openFile  func(string, int, os.FileMode) (*os.File, error)
	syncFile  func(*os.File) error // after each batch
	closeFile func(*os.File) error // at the end of a stop
}

func logSettings(s Storage) logConfig {
	return logConfig{storage: s, limit: maxLogBytes, pause: defaultReservePause, openFile: os.OpenFile, syncFile: syncActive, closeFile: (*os.File).Close}
}

// newLog builds the log for path from cfg, not yet opened or started.
func newLog(path string, cfg logConfig) *securityLog {
	l := &securityLog{
		path:      path,
		limit:     cfg.limit,
		openFile:  cfg.openFile,
		syncFile:  cfg.syncFile,
		closeFile: cfg.closeFile,
		producers: newGate(),
		queue:     make(chan entry, queueSize),
		evictCh:   make(chan entry, 1),
		done:      make(chan struct{}),
	}
	l.ended = make(chan struct{})
	l.refuse = cfg.storage.Refuse
	l.reserves = newReserves(path, cfg.storage.Reserve, cfg.pause)
	return l
}

// openStored opens the log at path with s and the production values.
func openStored(ctx context.Context, path string, s Storage) (*securityLog, error) {
	return openLog(ctx, path, logSettings(s))
}

// openLog writes to path from its logical end, creating it private to this
// user, and starts the archiver unless cfg names no archive folder; the
// archiver runs until ctx ends or a stop. It refuses a log that a later version
// went on in (schema.go).
func openLog(ctx context.Context, path string, cfg logConfig) (*securityLog, error) {
	owner, err := securitylog.Own(path)
	if err != nil {
		return nil, err
	}
	l := newLog(owner.Path(), cfg)
	l.owner = owner
	if err := checkSchema(ctx, l.path, cfg.storage.Archive); err != nil {
		return nil, errors.Join(err, l.releaseOwner())
	}
	if err := l.open(); err != nil {
		return nil, errors.Join(err, l.releaseOwner())
	}
	if cfg.storage.Archive != "" {
		l.archive = newArchiver(l, cfg.storage)
		l.archive.start(ctx)
	}
	go l.run()
	return l, nil
}

// commit queues r and waits until it is synced; a failed or full log, or a
// wait longer than commitWait, refuses it.
func (l *securityLog) commit(ctx context.Context, r *record) error {
	done, state := make(chan error, 1), new(atomic.Int32)
	if !l.enqueue(r, r.Kind.owed(), done, state) {
		return errLogFailed
	}
	ctx, cancel := context.WithTimeout(ctx, commitWait)
	defer cancel()
	start := time.Now()
	select {
	case err := <-done:
		if time.Since(start) >= slowSave {
			l.slow.Add(1)
		}
		return err
	case <-ctx.Done():
		if !state.CompareAndSwap(entryQueued, entryWithdrawn) {
			return errLogTaken
		}
		if r.Kind.owed() {
			l.miss(r.Kind)
		}
		return errLogTimeout
	}
}

// note queues r without waiting, counting it as lost when it cannot be.
func (l *securityLog) note(r *record) { l.hand(r, r.Kind.owed()) }

// hand is note for a record whose loss makes the stop incomplete when it is owed.
func (l *securityLog) hand(r *record, owed bool) {
	if !l.enqueue(r, owed, nil, nil) {
		l.loseNotes(lossOf(r))
	}
}

func lossOf(r *record) uint64 {
	if r == nil || r.Kind != kindSummary {
		return 1
	}
	var total uint64
	for _, count := range r.Counts {
		total += count
	}
	return total
}

func (l *securityLog) loseNotes(n uint64) {
	l.lost.Add(n)
	l.dropped.Add(n)
}

// enqueue stamps and queues r. The last quarter of the queue is kept for
// admissions, so a flood of refusals never refuses a request that passed.
func (l *securityLog) enqueue(r *record, owed bool, done chan error, state *atomic.Int32) bool {
	if r == nil {
		return false
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.closed {
		// The last producer has returned, so nobody has a right to this record.
		l.miss(r.Kind)
		return false
	}
	if done == nil && !take(&l.notes, noteRoom) {
		if owed {
			l.miss(r.Kind)
		}
		return false
	}
	r.Seq, r.Time = l.seq.Add(1), time.Now().UTC()
	if len(r.Method) > maxMethod {
		r.Method = r.Method[:maxMethod]
	}
	if len(r.Path) > maxPath {
		r.Path = r.Path[:maxPath]
	}
	e := entry{line: appendRecord(nil, r), done: done, state: state}
	if done == nil {
		e.loss = lossOf(r)
	}
	if owed {
		e.owed = r.Kind
	}
	select {
	case l.queue <- e:
		l.pending.Add(1)
		return true
	default:
		if done == nil {
			l.notes.Add(-1)
		}
		if owed {
			l.miss(r.Kind)
		}
		return false
	}
}
