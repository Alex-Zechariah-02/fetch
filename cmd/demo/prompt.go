// Prompts for a secret: one line read from standard input without showing it.
// A prompt ends with its answer, with its context or on an interrupt or
// SIGTERM, and leaves the terminal in the mode it found; a failure to do so is
// its only error.

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// errStopped reports a prompt that ended without its answer. It is a
// context.Canceled, so a run that is stopping can tell it from a failure.
var errStopped = classify(context.Canceled, errors.New("stopped at the prompt"))

// signalWait bounds the wait for the signal behind an end of input: Windows
// delivers it within milliseconds.
const signalWait = 200 * time.Millisecond

// readSecretLine prompts for one line of standard input.
func readSecretLine(ctx context.Context, prompt string) (string, error) {
	return readSecretFrom(ctx, prompt, stdinLines)
}

// readSecretFrom prompts for one line of r. Input that is not a terminal,
// such as a pipe, is read as it is: nothing shows it. After errStopped the
// read may still be blocked and ends with the process, so the caller must not
// read r again.
func readSecretFrom(ctx context.Context, prompt string, r *bufio.Reader) (line string, err error) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	if ctx.Err() != nil {
		return "", errStopped
	}
	fmt.Print(prompt)
	defer fmt.Println()
	terminal := false
	if r == stdinLines {
		// Hidden here, not in the reading goroutine, which could hide the input again after a stop showed it.
		show, hideErr := hideInput()
		if hideErr != nil {
			return "", hideErr
		}
		if show != nil {
			terminal = true
			defer func() {
				if failure := show(); failure != nil {
					// Alone: joined to errStopped it would read as a stop and get lost.
					line, err = "", fmt.Errorf("restoring the terminal: %w", failure)
				}
			}()
		}
	}
	type answer struct {
		line string
		err  error
	}
	// The one result is buffered, so a read that outlasts the prompt never blocks on it.
	read := make(chan answer, 1)
	go func() {
		line, err := readLineFrom(r)
		read <- answer{line, err}
	}()
	select {
	case <-ctx.Done():
		return "", errStopped
	case got := <-read:
		if terminal && errors.Is(got.err, io.EOF) {
			// A Windows console answers Ctrl+C with an end of input, which can come before the signal.
			select {
			case <-ctx.Done():
			case <-time.After(signalWait):
			}
		}
		if ctx.Err() != nil {
			return "", errStopped
		}
		return got.line, got.err
	}
}
