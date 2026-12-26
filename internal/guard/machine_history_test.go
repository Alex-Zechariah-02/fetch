// The model of the security log that the random sequences of machine_log_test.go
// check it against, written from docs/modes.md and the storage contract:
// what each request must be answered, and what the folders must hold.

package guard

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

const (
	stateLimit = 1024 // the rotation size: about four records
	// stateFiles is the documented bound of the log folder in rotated files.
	stateFiles = 8
	// stateRetry is the documented pause between tries of a log that cannot write.
	stateRetry = time.Second
	// statePass is the longest wait for the archive task without a rotation.
	statePass = 10 * time.Second
)

// logModel is what the documents say about one log's history.
type logModel struct {
	refuse   bool
	budget   int64
	failing  bool      // the log refused its last batch
	tried    time.Time // the request that the log failed at; later tries can be the archiver's
	touched  time.Time // the last request or change of a fault
	cut      bool      // the active file's handle is gone
	healed   int       // the recoveries reported when it went
	replaced int64     // files that a failed write can have set aside
	hurt     bool      // a fault was present since the log last worked
	away     bool      // the archive folder is not the log's own

	answered map[string]bool   // admitted requests by ID
	notes    int               // refusals and outcomes that need a record or a count
	lost     uint64            // records lost in ended runs
	reported uint64            // losses in the records before this run
	records  map[string]record // every record line ever read
	home     map[string]string // the file that holds each line
	sizes    map[string]int64  // the size of each rotated file ever read
	evicted  map[string]bool   // files named by log.evicted
}

func newLogModel(refuse bool, budget int64) logModel {
	return logModel{refuse: refuse, budget: budget, answered: map[string]bool{}, records: map[string]record{},
		home: map[string]string{}, sizes: map[string]int64{}, evicted: map[string]bool{}}
}

// losses sums the lost members of every record read.
func (m *logModel) losses() uint64 {
	var sum uint64
	for _, r := range m.records {
		sum += r.Lost
	}
	return sum
}

// unread reports that a file was evicted before the test could read it, as when
// one pass evicts many: what it held, evictions too, is then unknown.
func (m *logModel) unread() bool {
	for name := range m.evicted {
		if _, known := m.sizes[name]; !known {
			return true
		}
	}
	return false
}

// guardStatus is the part of GET /guard that the model compares.
type guardStatus struct {
	Failed  bool   `json:"log_failed"`
	Lost    uint64 `json:"log_records_lost"`
	Usable  bool   `json:"log_archive_ok"`
	Waiting int    `json:"log_pending_files"`
	Stored  int64  `json:"log_archive_bytes"`
	Healed  int    `json:"log_recoveries"`
}

func readStatus(t *rapid.T, g *Guard) guardStatus {
	w := httptest.NewRecorder()
	g.Status(w, httptest.NewRequest(http.MethodGet, "/guard", nil))
	var s guardStatus
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatalf("GET /guard: %v", err)
	}
	return s
}

// read takes the content of every folder into the model and checks each
// record against what was read before.
func (m *logMachine) read(t *rapid.T) {
	present := map[string]bool{}
	for _, dir := range []string{m.live, m.archive, m.aside, m.taken} {
		files, err := readLogFolder(dir, "orders")
		if err != nil {
			t.Fatalf("reading the log: %v", err)
		}
		for _, f := range files {
			present[f.plain] = true
			m.take(t, f)
		}
	}
	unread := m.unread()
	for name := range m.sizes {
		if present[name] {
			continue
		}
		if !m.evicted[name] && !unread {
			t.Fatalf("%s is gone without a log.evicted record", name)
		}
		if m.refuse {
			t.Fatalf("%s was deleted in refuse mode", name)
		}
	}
	for id := range m.answered {
		if !m.held[id] && !unread {
			t.Fatalf("request %s was served without its record", id)
		}
	}
}

// take adds one file's records to the model.
func (m *logMachine) take(t *rapid.T, f logFile) {
	if f.plain != LogFile("orders") {
		if size, known := m.sizes[f.plain]; known && size != f.size {
			t.Fatalf("%s holds %d bytes of records, %d before", f.plain, f.size, size)
		}
		m.sizes[f.plain] = f.size
	}
	inFile := map[string]bool{}
	for _, line := range f.lines {
		home := m.home[line]
		if inFile[line] || home != "" && home != f.plain && home != LogFile("orders") {
			t.Fatalf("%s repeats a record of %s: %s", f.plain, home, line)
		}
		inFile[line], m.home[line] = true, f.plain
		if _, known := m.records[line]; known {
			continue
		}
		r, err := decodeLine(line)
		if err != nil {
			t.Fatalf("%s: %v", f.plain, err)
		}
		m.records[line] = r
		switch r.Kind {
		case kindAdmitted:
			m.held[r.RequestID] = true
		case kindRejected, kindHandled:
			m.written++
		case kindEvicted:
			m.evicted[r.File] = true
		case kindRecovered:
			m.recovered(t, r)
		case kindSummary, kindLoss, kindBlocked, kindArchived:
			// losses reads their counts; no other rule needs them.
		}
	}
}

// recovered checks that log.recovered names the end of the replaced file's
// last synced batch.
func (m *logMachine) recovered(t *rapid.T, r record) {
	if r.Reason != "sync_failed" || r.File == "" {
		return
	}
	m.replaced++
	if size, known := m.sizes[r.File]; known && r.Offset != size {
		t.Fatalf("log.recovered names offset %d of %s, which holds %d bytes", r.Offset, r.File, size)
	}
}

// observe takes what the archiver's own records met since the last request: a
// fault, or the replacement of a lost file. In refuse mode a full folder can
// have stopped the log and have room again since.
func (m *logMachine) observe(t *rapid.T, s guardStatus) {
	m.cut = m.cut && s.Healed == m.healed
	if !s.Failed || m.failing {
		return
	}
	if !m.hurt && !m.refuse {
		t.Fatalf("the log fails without a fault")
	}
	m.failing, m.touched = true, time.Now()
}

// Check holds after each action, with every goroutine of the log at rest.
func (m *logMachine) Check(t *rapid.T) {
	synctest.Wait()
	m.opens.Lock()
	spun := m.opens.spun
	m.opens.Unlock()
	if spun {
		t.Fatalf("the log opened its file over and over without a pause")
	}
	m.read(t)
	s := readStatus(t, m.guard)
	if got := m.written + int(m.lost+s.Lost); got > m.notes || got < m.notes && !m.unread() {
		t.Fatalf("%d refusals and outcomes written, %d counted as lost, want %d in all", m.written, m.lost+s.Lost, m.notes)
	}
	if sum := m.losses(); sum > m.reported+s.Lost {
		t.Fatalf("records report %d losses in this run, %d happened", sum-m.reported, s.Lost)
	}
	m.observe(t, s)
	if m.away && s.Usable {
		t.Fatalf("an archive that is away is reported as usable")
	}
	if m.refuse && m.budget > 0 && m.folderBytes(t, m.archive) > m.budget {
		t.Fatalf("the archive holds %d bytes in refuse mode, over its bound %d", m.folderBytes(t, m.archive), m.budget)
	}
	// A failed write sets its file aside whether there is room or not, and
	// log.recovered names it once the log can write.
	aside := m.replaced
	if m.failing {
		aside++
	}
	if held := m.waiting(t); m.refuse && held > (stateFiles-1+aside)*stateLimit {
		t.Fatalf("the log folder holds %d bytes of rotated files in refuse mode, with no place for the active one", held)
	}
	if m.away {
		if files, err := readLogFolder(m.archive, "orders"); err != nil || len(files) > 0 {
			t.Fatalf("%d files in a folder that is not the log's archive (%v)", len(files), err)
		}
	}
}

func (m *logMachine) folderBytes(t *rapid.T, dir string) int64 {
	files, err := readLogFolder(dir, "orders")
	if err != nil {
		t.Fatal(err)
	}
	var sum int64
	for _, f := range files {
		sum += f.stored
	}
	return sum
}

// full reports that the log folder has no room for another file in refuse
// mode: what waits, and room for two.
func (m *logMachine) full(t *rapid.T) bool {
	return m.refuse && m.waiting(t)+2*stateLimit > stateFiles*stateLimit
}

// waiting is the size of the rotated files in the log folder, each at most one
// file's size; a copy whose original is still there is no other file.
func (m *logMachine) waiting(t *rapid.T) int64 {
	entries, err := os.ReadDir(m.live)
	if err != nil {
		t.Fatal(err)
	}
	sizes := map[string]int64{}
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), ".gz")
		if name == LogFile("orders") || filepath.Ext(name) != ".log" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		sizes[name] = max(sizes[name], min(info.Size(), stateLimit))
	}
	var held int64
	for _, size := range sizes {
		held += size
	}
	return held
}

// rotatedNames lists the rotated files of a folder, oldest first.
func rotatedNames(t *rapid.T, dir string) []string {
	files, err := readLogFolder(dir, "orders")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range files {
		if f.plain == LogFile("orders") {
			continue
		}
		name := f.plain
		if f.packed {
			name += ".gz"
		}
		names[name] = true
	}
	return slices.Sorted(maps.Keys(names))
}
