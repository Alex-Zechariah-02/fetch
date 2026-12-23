//go:build !windows

// Non-Windows process and terminal support: password input without echo,
// process interruption, the operator lock file and private directory creation.

package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// readSecretLine reads one line from the terminal without showing it, with
// no outside program, so it works in the minimal container image too. Input
// that is not a terminal, such as a pipe, is read as it is: nothing shows it.
func readSecretLine(prompt string) (string, error) {
	return readSecretFrom(prompt, stdinLines)
}

func readSecretFrom(prompt string, r *bufio.Reader) (string, error) {
	fmt.Print(prompt)
	defer fmt.Println()
	if r != stdinLines {
		return readLineFrom(r)
	}
	terminal := int(os.Stdin.Fd())
	if !term.IsTerminal(terminal) {
		return readLineFrom(r)
	}
	line, err := term.ReadPassword(terminal)
	return string(line), err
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
		file.Close()
		return nil, err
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
