// Windows process and console support: hidden console input,
// process interruption, the operator lock file and private directory creation.

package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// hideInput stops the console on standard input from showing what is typed
// and returns the function that restores its mode, or nil when standard input
// is not a console.
func hideInput() (show func() error, err error) {
	console := windows.Handle(os.Stdin.Fd())
	if !term.IsTerminal(int(console)) {
		return nil, nil
	}
	var mode uint32
	if err := windows.GetConsoleMode(console, &mode); err != nil {
		return nil, err
	}
	if err := windows.SetConsoleMode(console, mode&^windows.ENABLE_ECHO_INPUT); err != nil {
		return nil, err
	}
	return func() error { return windows.SetConsoleMode(console, mode) }, nil
}

func newProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func interruptProcess(cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return fmt.Errorf("process id %d out of range", pid)
	}
	// Windows gives the ID of an ended child to a later process. Signal 0 ends nothing
	// and asks the handle, which Wait releases.
	if err := cmd.Process.Signal(syscall.Signal(0)); errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.EINVAL) {
		return os.ErrProcessDone
	}
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid))
}

func lockEarlierDemo(path string) (*os.File, error) {
	// A link in place of the lock would create or lock a file elsewhere.
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("lock file %s must be a regular file", path)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// Exclusive and non-blocking: another process holding it is refused at once, not waited for.
	if err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{}); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

// The new directory receives its DACL atomically, before any signing key is
// written. Child files inherit current-user, SYSTEM and administrator access;
// broad permissions on a demonstration's parent are not inherited.
func privateDirectory(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}
	if err := windows.CreateDirectory(name, &attributes); err != nil {
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// syncFolder does nothing on Windows: a directory handle cannot be flushed there.
func syncFolder(string) error { return nil }
