// The requests that read and write a terminal's mode on Linux.

package main

import "golang.org/x/sys/unix"

const (
	readTermios  = unix.TCGETS
	writeTermios = unix.TCSETS
)
