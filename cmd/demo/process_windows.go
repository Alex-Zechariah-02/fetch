// Windows process and console support: password input without echo,
// process interruption, the operator lock file and private directory creation.

package main

import (
	"bufio"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// readSecretLine reads one line from the console without showing it. Input
// that is not a console, such as a pipe, is read as it is: nothing shows it.
func readSecretLine(prompt string) (string, error) {
	return readSecretFrom(prompt, stdinLines)
}

func readSecretFrom(prompt string, r *bufio.Reader) (line string, err error) {
	fmt.Print(prompt)
	if r != stdinLines {
		defer fmt.Println()
		return readLineFrom(r)
	}
	console := windows.Handle(os.Stdin.Fd())
	var mode uint32
	if windows.GetConsoleMode(console, &mode) != nil {
		defer fmt.Println()
		return readLineFrom(r)
	}
	// Echo off while the administrator password is typed; the old mode returns after the read.
	if err := windows.SetConsoleMode(console, mode&^windows.ENABLE_ECHO_INPUT); err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, windows.SetConsoleMode(console, mode))
		fmt.Println()
	}()
	return readLineFrom(r)
}

func newProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func interruptProcess(cmd *exec.Cmd) error {
	pid := cmd.Process.Pid
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return fmt.Errorf("process id %d out of range", pid)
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
