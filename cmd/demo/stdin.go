// Stopping a command: on an interrupt or SIGTERM and, with -stdin, at the
// end of standard input. Standard input has one reader per process, because
// the demo runs one command and then exits, and closing standard input does
// not interrupt a blocked read on a Windows console or on Linux.

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// watch reads an input to its end once: done closes after err is set, nil
// at the end of the input.
type watch struct {
	once sync.Once
	stopped
}

// inputEnd is the watch of standard input; a read still blocked when the
// command returns ends with the process.
var inputEnd = &watch{stopped: stopped{done: make(chan struct{})}}

// start reads r to its end, on the first call only: a later r is never read.
func (w *watch) start(r io.Reader) *watch {
	w.once.Do(func() {
		go func() {
			if _, err := io.Copy(io.Discard, r); err != nil {
				w.err = fmt.Errorf("standard input: %w", err)
			}
			close(w.done)
		}()
	})
	return w
}

// watchInput is the watch of standard input with stdin, else nil.
func watchInput(stdin bool) *watch {
	if !stdin {
		return nil
	}
	return inputEnd.start(stdinLines)
}

// stopContext ends on an interrupt or SIGTERM and, when input is not nil,
// also at the end of input, with input's read error as its cause. The
// caller calls stop when done; stop waits for the goroutine it started.
func stopContext(input *watch) (ctx context.Context, stop context.CancelFunc) {
	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithCancelCause(signals)
	if input == nil {
		return ctx, func() {
			cancel(nil)
			stopSignals()
		}
	}
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-input.done:
			cancel(input.err)
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		cancel(nil)
		<-watched
		stopSignals()
	}
}

// stopCause is why ctx ended: nil for a stop, else its cause, such as a read
// error of standard input.
func stopCause(ctx context.Context) error {
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return nil
}
