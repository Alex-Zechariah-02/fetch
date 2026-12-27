// One file at fault never stops the others, never makes the archive unusable and
// never costs a whole copy.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// faulty is a log with two rotated files, the first of which gets a fault.
type faulty struct {
	*testing.T
	r      *archiver
	file   securitylog.File
	copied string // its path in the archive
}

// pack compresses the file in the log folder, as while the archive was away.
func (f *faulty) pack() {
	f.Helper()
	e, err := pack(f.Context(), f.file.Path(), f.r.live, unboundedArchive)
	if err != nil {
		f.Fatal(err)
	}
	remove(f.T, f.file.Path())
	f.file.Name, f.file.Packed, f.file.Bytes = f.file.Name+securitylog.PackedSuffix, true, e.Archived
}

// store gives the archive a copy of the file and no receipt, as before a crash.
func (f *faulty) store() {
	f.Helper()
	if _, copied, err := f.r.deliver(f.Context(), f.file); err != nil || !copied {
		f.Fatalf("storing the copy: %t (%v)", copied, err)
	}
}

func damageHeader(data []byte)  { data[0] ^= 0xff }
func damagePayload(data []byte) { data[len(data)*3/4] ^= 0xff }

func TestOneFaultyFileHurtsNoOther(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fault    func(f *faulty)
		gone     bool // whether the file leaves the log folder
		state    fileState
		receipts int
		whole    bool // whether the archive's copy must stay as it is
	}{
		"cannot be read": {state: fileUnread, fault: func(f *faulty) {
			if runtime.GOOS == "windows" || os.Geteuid() == 0 {
				f.Skip("no mode bit keeps this user from reading")
			}
			path := f.file.Path()
			if err := os.Chmod(path, 0); err != nil {
				f.Fatal(err)
			}
			f.Cleanup(func() {
				if err := os.Chmod(path, 0o600); err != nil {
					f.Error(err)
				}
			})
		}},
		"damaged header": {state: fileDamaged, fault: func(f *faulty) {
			f.pack()
			quietly(f.T, f.file.Path(), damageHeader)
		}},
		"damaged header beside a whole copy": {state: fileUnproven, whole: true, fault: func(f *faulty) {
			f.pack()
			f.store()
			quietly(f.T, f.file.Path(), damageHeader)
		}},
		"damaged payload beside a whole copy": {state: fileSpare, whole: true, fault: func(f *faulty) {
			f.pack()
			f.store()
			quietly(f.T, f.file.Path(), damagePayload)
		}},
		"both damaged": {state: fileDamaged, whole: true, fault: func(f *faulty) {
			f.pack()
			f.store()
			quietly(f.T, f.file.Path(), damagePayload)
			quietly(f.T, f.copied, damagePayload)
		}},
		"damaged copy": {gone: true, receipts: 1, fault: func(f *faulty) {
			f.pack()
			f.store()
			quietly(f.T, f.copied, damagePayload)
		}},
		"damaged payload alone": {state: fileDamaged, fault: func(f *faulty) {
			f.pack()
			quietly(f.T, f.file.Path(), damagePayload)
		}},
		"foreign file at the name": {state: fileTaken, whole: true, fault: func(f *faulty) {
			f.pack()
			plantFile(f.T, f.copied, "foreign")
		}},
		"foreign file at the name of a plain file": {gone: true, receipts: 1, whole: true, fault: func(f *faulty) {
			plantFile(f.T, f.copied, "foreign")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, s := owned(t)
			first, next := "orders-security-2026-01-01T00-00-00.000.log", "orders-security-2026-01-02T00-00-00.000.log"
			writeRotation(t, r.live, first)
			writeRotation(t, r.live, next)
			f := &faulty{T: t, r: r, file: securitylog.File{Name: first, Dir: r.live}, copied: filepath.Join(s.Archive, first+securitylog.PackedSuffix)}
			tc.fault(f)
			before := ""
			if tc.whole {
				before = readText(t, f.copied)
			}
			for range 3 {
				r.pass(t.Context())
				if !r.usable.Load() {
					t.Fatal("the archive is reported unusable")
				}
			}
			if _, err := os.Stat(filepath.Join(r.live, next)); !os.IsNotExist(err) {
				t.Errorf("the next file is not archived (%v)", err)
			}
			if _, err := os.Stat(f.file.Path()); os.IsNotExist(err) != tc.gone {
				t.Errorf("the file: %v, want it gone %t", err, tc.gone)
			}
			if tc.whole && readText(t, f.copied) != before {
				t.Error("the file in the archive changed")
			}
			if _, err := os.Stat(f.copied); !tc.whole && os.IsNotExist(err) == tc.gone {
				t.Errorf("the file in the archive: %v, want it there %t", err, tc.gone)
			}
			if n := r.receipts(t, f.file); n != tc.receipts {
				t.Errorf("%d receipts, want %d", n, tc.receipts)
			}
			// One try in three passes: the file rests.
			if p := r.recorded[f.file.Name]; !tc.gone && (p == nil || p.state != tc.state || p.wait != firstRest) {
				t.Errorf("the file is remembered as %+v, want state %d after one try", p, tc.state)
			}
		})
	}
}

// Serial: captureStderr swaps the process's os.Stderr.
// A file that cannot be deleted is neither copied nor recorded, however often the
// API starts, and each start says it once.
func TestHeldFileCostsNoReceipt(t *testing.T) {
	r, s := owned(t)
	f := securitylog.File{Name: "orders-security.log.1", Dir: r.live}
	writeRotation(t, r.live, f.Name)
	free := pin(t, f.Path())
	for range 3 {
		clear(r.recorded)
		printed := captureStderr(t, func() {
			for range 3 {
				r.pass(t.Context())
			}
		})
		if n := strings.Count(printed, f.Name+" stays in the log folder"); n != 1 {
			t.Errorf("three passes named the file %d times, want once:\n%s", n, printed)
		}
	}
	if n := r.receipts(t, f); n != 0 {
		t.Errorf("%d receipts, want none", n)
	}
	if _, err := os.Stat(filepath.Join(s.Archive, f.Name+securitylog.PackedSuffix)); !os.IsNotExist(err) {
		t.Errorf("the held file was copied (%v)", err)
	}
	if err := r.evict(t.Context(), f, "log_budget", 0); !errors.Is(err, securitylog.ErrUnreadable) {
		t.Errorf("evicting the held file: %v, want %v, which lets the pass go on", err, securitylog.ErrUnreadable)
	}
	if n := count(fileRecords(t, r.log.path), kindEvicted); n != 0 {
		t.Errorf("%d evictions recorded, want none", n)
	}
	free()
	r.pass(t.Context())
	if _, err := os.Stat(f.Path()); !os.IsNotExist(err) {
		t.Errorf("the file is still there once nobody holds it (%v)", err)
	}
}

// An error of an unknown kind is the file's while the folders work, and theirs
// when they do not.
func TestUnknownErrorAsksTheFolders(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]bool{"folders work": false, "archive broken": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, s := owned(t)
			f := securitylog.File{Name: "orders-security.log.1", Dir: r.live}
			writeRotation(t, r.live, f.Name)
			if broken {
				unplug(t, s.Archive)
			}
			p := &recorded{}
			err := r.decide(t.Context(), f, p, errors.New("unknown"))
			if (err != nil) != broken || r.usable.Load() == broken || (p.wait != 0) == broken {
				t.Errorf("the pass ends: %v, the archive usable %t, the file rests %v; want the folder at fault %t", err, r.usable.Load(), p.wait, broken)
			}
		})
	}
}

// Without a receipt nothing is deleted, and the pass ends: no other file could
// be recorded.
func TestRefusedReceiptEndsThePass(t *testing.T) {
	t.Parallel()
	r, _ := owned(t)
	names := []string{"orders-security-2026-01-01T00-00-00.000.log", "orders-security-2026-01-02T00-00-00.000.log"}
	for _, name := range names {
		writeRotation(t, r.live, name)
	}
	log, ended := r.log, make(chan struct{})
	close(ended)
	r.log = &securityLog{path: log.path, limit: log.limit, done: ended}
	for _, f := range []securitylog.File{{Name: names[0], Dir: r.live}} {
		if err := r.archive(t.Context(), f); !errors.Is(err, errReceipt) {
			t.Errorf("archiving into a closed log: %v, want %v", err, errReceipt)
		}
		if _, err := os.Stat(f.Path()); err != nil {
			t.Errorf("the file without a receipt: %v", err)
		}
	}
	r.log = log
	if !r.usable.Load() {
		t.Error("the archive is reported unusable")
	}
}
