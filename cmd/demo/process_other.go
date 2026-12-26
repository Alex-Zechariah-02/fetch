//go:build !windows

// Non-Windows process and terminal support: hidden terminal input,
// process interruption, the operator lock file and private directory creation.

package main

import (
	"errors"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// hideInput stops the terminal on standard input from showing what is typed
// and returns the function that restores its mode, or nil when standard input
// is not a terminal. It needs no outside program, so it works in the minimal
// container image too.
func hideInput() (show func() error, err error) {
	terminal := int(os.Stdin.Fd())
	if !term.IsTerminal(terminal) {
		return nil, nil
	}
	shown, err := unix.IoctlGetTermios(terminal, readTermios)
	if err != nil {
		return nil, err
	}
	hidden := *shown
	hidden.Lflag &^= unix.ECHO
	// Whole lines, Enter as their end and Ctrl+C as a signal, whatever mode the terminal was left in.
	hidden.Lflag |= unix.ICANON | unix.ISIG
	hidden.Iflag |= unix.ICRNL
	if err := unix.IoctlSetTermios(terminal, writeTermios, &hidden); err != nil {
		return nil, err
	}
	return func() error { return unix.IoctlSetTermios(terminal, writeTermios, shown) }, nil
}

func newProcessGroup(*exec.Cmd) {}

func interruptProcess(cmd *exec.Cmd) error {
	return cmd.Process.Signal(os.Interrupt)
}

func lockEarlierDemo(path string) (*os.File, error) {
	// O_NOFOLLOW: a link in place of the lock would create or lock a file elsewhere.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	// Exclusive and non-blocking: another process holding it is refused at once, not waited for.
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func privateDirectory(path string) error {
	// 0700 at creation: only this user enters, so files written inside stay private.
	return os.Mkdir(path, 0o700)
}

// syncFolder makes a file's new name in dir durable.
func syncFolder(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(handle.Sync(), handle.Close())
}
