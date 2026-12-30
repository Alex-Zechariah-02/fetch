// The faults of the log machine: what an open of the active file meets, a write
// that fails, an archive disk that goes, files moved away, a crash.

package guard

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// openFault is what the next opens of the active file meet.
type openFault int32

const (
	openWorks  openFault = iota
	openFull             // no space for a new file
	openBroken           // an I/O error
	openLocked           // a file that takes no write
	openVoid             // a device that takes writes and cannot sync them
)

// spin counts the opens of one moment: past any number that one action needs,
// it lets time pass, because a loop without a pause would never end the test.
func (m *logMachine) spin() {
	m.opens.Lock()
	if now := time.Now(); !now.Equal(m.opens.at) {
		m.opens.at, m.opens.count = now, 0
	}
	m.opens.count++
	m.opens.spun = m.opens.spun || m.opens.count > 100
	spun := m.opens.spun
	m.opens.Unlock()
	if spun {
		<-time.After(time.Second)
	}
}

func (m *logMachine) open(name string, flags int, mode os.FileMode) (*os.File, error) {
	if filepath.Base(name) != LogFile("orders") {
		return os.OpenFile(name, flags, mode)
	}
	m.spin()
	switch openFault(m.fault.Load()) {
	case openFull:
		return nil, &os.PathError{Op: "open", Path: name, Err: fullDisk()}
	case openBroken:
		return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EIO}
	case openVoid:
		return os.OpenFile(os.DevNull, os.O_RDWR, 0)
	case openLocked:
		file, err := os.OpenFile(name, flags, mode)
		if err != nil {
			return nil, err
		}
		if err := file.Close(); err != nil {
			return nil, err
		}
		return os.Open(name)
	case openWorks:
	}
	return os.OpenFile(name, flags, mode)
}

// Fault changes what the next open of the active file meets.
func (m *logMachine) Fault(t *rapid.T) {
	fault := rapid.SampledFrom([]openFault{openWorks, openFull, openBroken, openLocked, openVoid}).Draw(t, "fault")
	m.fault.Store(int32(fault))
	m.touched, m.hurt = time.Now(), m.hurt || fault != openWorks
}

// Cut takes the active file from the log, so its next write is refused.
func (m *logMachine) Cut(t *rapid.T) {
	if m.failing || m.cut {
		t.Skip("the log fails already")
	}
	if err := m.guard.log.file.Close(); err != nil {
		t.Fatal(err)
	}
	m.cut, m.hurt, m.healed = true, true, readStatus(t, m.guard).Healed
}

// Fill is a write that met a full disk, with room again at the next try.
func (m *logMachine) Fill(t *rapid.T) {
	if m.failing || m.cut {
		t.Skip("the log fails already")
	}
	m.guard.log.recordFailure(fullDisk())
	m.failing, m.hurt, m.tried, m.touched = true, true, time.Now(), time.Now()
}

// Unplug takes the archive disk away and can leave its empty mount point.
func (m *logMachine) Unplug(t *rapid.T) {
	if m.away {
		t.Skip("away already")
	}
	rename(t, m.archive, m.aside)
	if rapid.Bool().Draw(t, "mount point") {
		if err := os.Mkdir(m.archive, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	m.away = true
	synctest.Sleep(statePass)
}

func (m *logMachine) Plug(t *rapid.T) {
	if !m.away {
		t.Skip("not away")
	}
	m.plug(t)
}

func (m *logMachine) plug(t *rapid.T) {
	if !m.away {
		return
	}
	if err := os.RemoveAll(m.archive); err != nil {
		t.Fatal(err)
	}
	rename(t, m.aside, m.archive)
	m.away = false
	synctest.Sleep(statePass)
}

// MoveAway is the operator who makes room by moving rotated files out.
func (m *logMachine) MoveAway(t *rapid.T) {
	names := rotatedNames(t, m.live)
	if len(names) == 0 {
		t.Skip("no rotated file")
	}
	for _, name := range names[:rapid.IntRange(1, len(names)).Draw(t, "files")] {
		rename(t, filepath.Join(m.live, name), filepath.Join(m.taken, name))
	}
	m.touched = time.Now()
}

// Restart stops the log, can leave what a crash leaves at the end of the
// active file, and starts it again.
func (m *logMachine) Restart(t *rapid.T) {
	m.stop(t)
	tail := rapid.SampledFrom([]string{"", tornLine, strings.Repeat("\x00", 64), tornLine + strings.Repeat("\x00", 64)}).Draw(t, "tail")
	active := filepath.Join(m.live, LogFile("orders"))
	if data, err := os.ReadFile(active); err == nil && tail != "" {
		if err := os.WriteFile(active, append(bytes.TrimRight(data, "\x00"), tail...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Longer than the milliseconds that rotations of one moment put ahead of the clock.
	synctest.Sleep(time.Second)
	fault := openFault(m.fault.Swap(int32(openWorks)))
	closed := fault == openFull || fault == openBroken
	if closed {
		m.fault.Store(int32(fault))
	}
	if err := m.start(t); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if !closed {
		return
	}
	if !readStatus(t, m.guard).Failed {
		t.Fatalf("the log works without its file")
	}
	m.fault.Store(int32(openWorks))
	synctest.Sleep(stateRetry)
	if readStatus(t, m.guard).Failed {
		t.Fatalf("the log did not open once it could")
	}
}
