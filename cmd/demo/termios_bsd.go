//go:build darwin || dragonfly || freebsd || netbsd || openbsd

// The requests that read and write a terminal's mode on macOS and the BSDs.

package main

import "golang.org/x/sys/unix"

const (
	readTermios  = unix.TIOCGETA
	writeTermios = unix.TIOCSETA
)
