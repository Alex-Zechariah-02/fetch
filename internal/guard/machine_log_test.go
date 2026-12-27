// Random sequences of requests, disk faults, archive disconnects, restarts and
// waits on one API's security log, compared after each step with the model of
// machine_history_test.go.

package guard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// logMachine runs one guard, its folders and the model beside it.
type logMachine struct {
	logModel
	live, archive, aside, taken string
	reserve                     int64
	fault                       atomic.Int32
	guard                       *Guard
	handler                     http.Handler
	runs                        int
	mu                          sync.Mutex
	opens                       struct {
		sync.Mutex
		at    time.Time
		count int
		spun  bool // the log opened its file again and again without a pause
	}
	early string // the first request whose handler ran before its record was on disk
	alone bool   // one request runs, so its handler reads the active file
}

// start opens the log as a new process does.
func (m *logMachine) start(t *rapid.T) error {
	cfg := logSettings(Storage{Archive: m.archive, ArchiveBytes: m.budget, Refuse: m.refuse, MinFree: 1, Reserve: m.reserve})
	cfg.limit, cfg.openFile = stateLimit, m.open
	log, err := openLog(context.Background(), filepath.Join(m.live, LogFile("orders")), cfg)
	if err != nil {
		return err
	}
	table, err := newTable([]Operation{{ID: "ping", API: "orders", Method: http.MethodGet, Target: "/ping", Count: 1 << 20, Window: time.Minute}})
	if err != nil {
		t.Fatal(err)
	}
	m.runs++
	m.guard = &Guard{api: "orders", log: log, table: table, limiter: newLimiter()}
	m.guard.ids.prefix = fmt.Sprintf("run%d-", m.runs)
	m.guard.blocked.Store(&map[string]bool{})
	m.handler = m.guard.Wrap(http.HandlerFunc(m.serve))
	if m.failing {
		m.replaced++ // a stop while the log was down leaves the file set aside unnamed
	}
	m.failing, m.cut, m.hurt = false, false, false
	return nil
}

// serve is the API's own handler: its request's record is on disk already.
func (m *logMachine) serve(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	if !m.alone {
		return
	}
	id := r.Header.Get("X-Request-Id")
	active, err := os.ReadFile(filepath.Join(m.live, LogFile("orders")))
	if err == nil && strings.Contains(string(active), id) {
		return
	}
	// The admission can also have filled its file, which then rotated.
	rotated := readRotated(m.live, m.archive, m.aside)
	if !strings.Contains(rotated, id) {
		m.early = id
	}
}

// readRotated is the records of the rotated files in dirs, read at rest.
func readRotated(dirs ...string) string {
	synctest.Wait()
	var all strings.Builder
	for _, dir := range dirs {
		files, err := readLogFolder(dir, "orders")
		if err != nil {
			return err.Error()
		}
		for _, f := range files {
			if f.plain != LogFile("orders") {
				all.WriteString(strings.Join(f.lines, ""))
			}
		}
	}
	return all.String()
}

// send runs one request and adds its answer to the model.
func (m *logMachine) send(ctx context.Context) int {
	w := httptest.NewRecorder()
	m.handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/ping", nil))
	m.mu.Lock()
	defer m.mu.Unlock()
	m.notes++
	if w.Code == http.StatusOK {
		m.answered[w.Header().Get("X-Request-Id")] = true
	}
	return w.Code
}

// expect sends n requests and checks the answers against the model.
func (m *logMachine) expect(t *rapid.T, ctx context.Context, n int) {
	now := time.Now()
	m.observe(t, readStatus(t, m.guard))
	quiet := m.failing && now.Sub(m.tried) < stateRetry
	works := openFault(m.fault.Load()) == openWorks && ctx.Err() == nil
	mustServe := works && !m.full(t) && (!m.failing && !m.cut || m.failing && now.Sub(m.touched) >= stateRetry)
	mustRefuse := quiet || m.cut && !m.failing
	codes := make([]int, n)
	if m.alone = n == 1; m.alone {
		codes[0] = m.send(ctx)
		if codes[0] != http.StatusOK && mustServe && m.failing && m.refuse {
			// The archiver can have used the one try of this second, before it made room.
			synctest.Sleep(stateRetry)
			now = time.Now()
			codes[0] = m.send(ctx)
		}
	} else {
		var all sync.WaitGroup
		for i := range n {
			all.Go(func() { codes[i] = m.send(ctx) })
		}
		all.Wait()
	}
	synctest.Wait()
	if m.early != "" {
		t.Fatalf("the handler of %s ran before its record was on disk", m.early)
	}
	for _, code := range codes {
		switch {
		case code != http.StatusOK && code != http.StatusServiceUnavailable:
			t.Fatalf("answer %d", code)
		case code != http.StatusOK && mustServe && n == 1:
			t.Fatalf("refused with a log that can write")
		case code == http.StatusOK && mustRefuse:
			t.Fatalf("served while no record can be saved")
		}
	}
	failed := readStatus(t, m.guard).Failed
	if failed && !m.failing {
		if !m.hurt && !m.refuse {
			t.Fatalf("the log fails without a fault")
		}
		m.tried = now
	}
	if !failed {
		m.cut, m.hurt = false, openFault(m.fault.Load()) != openWorks
	}
	m.failing, m.touched = failed, now
}

func (m *logMachine) Request(t *rapid.T) { m.expect(t, context.Background(), 1) }

func (m *logMachine) Burst(t *rapid.T) {
	m.expect(t, context.Background(), rapid.IntRange(2, 5).Draw(t, "requests"))
}

// Series is one request after another, each in a batch of its own: enough to
// fill the log folder when nothing leaves it.
func (m *logMachine) Series(t *rapid.T) {
	if !m.refuse {
		t.Skip("the log folder has no bound that stops requests")
	}
	for range 15 {
		m.expect(t, context.Background(), 1)
	}
}

// Abandoned is a request whose client is gone: it is served or refused, and
// is served only with its record.
func (m *logMachine) Abandoned(t *rapid.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m.expect(t, ctx, 1)
}

func (m *logMachine) Wait(t *rapid.T) {
	d := rapid.SampledFrom([]time.Duration{400 * time.Millisecond, stateRetry - time.Millisecond, stateRetry, statePass, 2 * time.Minute}).Draw(t, "wait")
	synctest.Sleep(d)
}

// stop ends the run and settles its losses: a stop without an error has
// recorded each of them.
func (m *logMachine) stop(t *rapid.T) {
	lost := readStatus(t, m.guard).Lost
	m.guard.log.close()
	m.read(t)
	err := m.guard.log.result()
	// An outcome lost earlier keeps the stop incomplete, also once its loss is recorded.
	if end, ok := errors.AsType[*stopError](err); ok && !end.late && end.cause == nil && end.unsaved == 0 && len(end.refused) == 1 && end.refused[kindHandled] <= lost {
		err = nil
	}
	if err != nil {
		if !m.hurt && !m.failing {
			t.Fatalf("stop: %v", err)
		}
	} else if err := m.ended(lost); err != nil {
		t.Fatal(err)
	}
	m.lost, m.reported, m.unseen.losses = m.lost+lost, m.losses(), 0
}

// settle ends every fault: the log then serves, archives what waits and
// keeps each bound.
func (m *logMachine) settle(t *rapid.T) {
	m.fault.Store(int32(openWorks))
	m.plug(t)
	for _, name := range rotatedNames(t, m.live) {
		if m.refuse {
			rename(t, filepath.Join(m.live, name), filepath.Join(m.taken, name))
		}
	}
	m.touched = time.Now()
	synctest.Sleep(stateRetry)
	// The first request can meet a fault that nothing has met before it.
	m.expect(t, context.Background(), 1)
	synctest.Sleep(stateRetry)
	m.expect(t, context.Background(), 1)
	if m.failing {
		t.Fatalf("the log fails after its faults ended")
	}
	synctest.Sleep(statePass)
	m.Check(t)
	s := readStatus(t, m.guard)
	waiting := rotatedNames(t, m.live)
	if !s.Usable || s.Waiting != len(waiting) || !m.refuse && len(waiting) > 0 {
		t.Fatalf("archive usable %t, %d files reported as waiting, waiting: %v", s.Usable, s.Waiting, waiting)
	}
	if stored := m.folderBytes(t, m.archive); m.budget > 0 && stored > m.budget || stored != s.Stored {
		t.Fatalf("the archive holds %d bytes, reports %d, bound %d", stored, s.Stored, m.budget)
	}
	noPartialFiles(t, m.live)
	noPartialFiles(t, m.archive)
}

func TestLogMachine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		base, err := os.MkdirTemp(root, "")
		if err != nil {
			t.Fatal(err)
		}
		m := &logMachine{logModel: newLogModel(rapid.Bool().Draw(t, "refuse"), rapid.SampledFrom([]int64{2500, 1 << 30}).Draw(t, "archive bytes")),
			reserve: rapid.SampledFrom([]int64{0, 4096}).Draw(t, "reserve"),
			live:    filepath.Join(base, "log"), archive: filepath.Join(base, "archive"), aside: filepath.Join(base, "aside"), taken: filepath.Join(base, "taken")}
		for _, dir := range []string{m.live, m.taken} {
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		rapid.SyncTest(t, func(t *rapid.T) {
			if err := m.start(t); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { m.guard.log.close() })
			t.Repeat(rapid.StateMachineActions(m))
			m.settle(t)
			m.stop(t)
		})
		if err := os.RemoveAll(base); err != nil {
			t.Fatal(err)
		}
	})
}
