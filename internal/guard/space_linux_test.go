// A full disk on Linux, where /dev/full refuses every write for want of
// space: the writer releases the reserve file and tries once more.
// A seccomp bound answering ENOSPC and a file-size limit ending a write in
// SIGXFSZ play a fuller disk; both bind the process for good, so the tests
// that set them re-run themselves in a child process.

//go:build linux

package guard

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A batch that meets a full disk releases the reserve so the write can be
// tried again, and is refused when the retry fails too.
func TestLogFullDiskReleasesReserve(t *testing.T) {
	t.Parallel()
	var opens atomic.Int32
	// The log's lock file opens through the same seam; only the active file's later opens land on /dev/full.
	opener := func(name string, flag int, perm os.FileMode) (*os.File, error) {
		if strings.HasSuffix(name, ".lock") || opens.Add(1) == 1 {
			return os.OpenFile(name, flag, perm)
		}
		return os.OpenFile("/dev/full", os.O_RDWR, 0)
	}
	cfg := small(Storage{ArchiveBytes: 1 << 30, Reserve: 64 << 10})
	cfg.limit, cfg.openFile = 1, opener
	l, _ := archived(t, cfg)
	defer l.close()
	waitUntil(t, "the reserve", func() bool { _, err := os.Stat(l.reserves.general.path); return err == nil })
	// The first admission exceeds the 1-byte limit and rotates onto /dev/full.
	if err := admit(l, "GET"); err != nil {
		t.Fatal(err)
	}
	if err := admit(l, "GET"); err == nil {
		t.Fatal("a record admitted on a full disk")
	}
	if _, err := os.Stat(l.reserves.general.path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the reserve survived a full disk: %v", err)
	}
}

// A disk that cannot take the next 1 MiB zero-fill can still hold the
// record itself: the fill shrinks to the record's extent and the admission
// commits.
func TestRecordFitsWhenFillDoesNot(t *testing.T) {
	t.Parallel()
	if os.Getenv(childEnv) == "" {
		runChild(t)
		return
	}
	l, err := openLog(t.Context(), filepath.Join(t.TempDir(), "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	boundWrite(t, l.file.Fd(), 4096)
	result := admit(l, "GET")
	l.close()
	if result != nil {
		t.Fatal(result)
	}
}

// A fill a file-size limit stopped partway still wrote its zeros to disk:
// closing the log trims the file back to the end of its last record.
func TestPartialFillIsTrimmed(t *testing.T) {
	t.Parallel()
	if os.Getenv(childEnv) == "" {
		runChild(t)
		return
	}
	signal.Ignore(unix.SIGXFSZ)
	limit := unix.Rlimit{Cur: 65536, Max: 65536}
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "orders-security.log")
	l, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := admit(l, "GET"); err != nil {
		t.Logf("the admission was refused: %v", err)
	}
	l.close()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		t.Fatal("the closed log holds a zero byte")
	}
}

// childEnv marks the test process that is the re-run child of a test.
const childEnv = "GUARD_CHILD"

// runChild runs the calling test again in a child process, and fails t
// with the child's combined output when the child exits non-zero.
func runChild(t *testing.T) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), childEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child %s: %v\n%s", t.Name(), err, out)
	}
}

// boundWrite makes the kernel answer ENOSPC for pwrite calls on fd that
// reach past bound: a disk full past bound without a mount or privilege.
func boundWrite(t *testing.T, fd uintptr, bound uint32) {
	t.Helper()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	pass := uint32(unix.SECCOMP_RET_ALLOW)
	deny := uint32(unix.SECCOMP_RET_ERRNO | (uint32(unix.ENOSPC) & unix.SECCOMP_RET_DATA))
	// seccomp_data: nr @0; args[i] @16+8i as u64, low word first.
	ins := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 12, K: unix.SYS_PWRITE64},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 10, K: uint32(fd)},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 44},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 9, K: 0},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 40},
		{Code: unix.BPF_ST, K: 0},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 36},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 5, K: 0},
		{Code: unix.BPF_LDX | unix.BPF_W | unix.BPF_MEM, K: 0},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 32},
		{Code: unix.BPF_ALU | unix.BPF_ADD | unix.BPF_X},
		{Code: unix.BPF_JMP | unix.BPF_JGT | unix.BPF_K, Jt: 1, K: bound},
		{Code: unix.BPF_RET | unix.BPF_K, K: pass},
		{Code: unix.BPF_RET | unix.BPF_K, K: deny},
	}
	prog := unix.SockFprog{Len: uint16(len(ins)), Filter: &ins[0]}
	for range 8 {
		_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&prog)))
		switch errno {
		case 0:
			return
		case unix.ESRCH, unix.EBUSY:
			continue
		default:
			t.Fatalf("seccomp filter: %v", errno)
		}
	}
	t.Fatal("seccomp filter: thread sync retries exhausted")
}
