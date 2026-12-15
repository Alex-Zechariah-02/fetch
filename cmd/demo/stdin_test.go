// The stop of a command: the input watch reads once to the end and keeps
// its read error, stopContext ends at that end with the error as its cause,
// and stop returns while a read is still blocked.

package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func newWatch() *watch {
	return &watch{stopped: stopped{done: make(chan struct{})}}
}

func TestWatchReadsToTheEndOnce(t *testing.T) {
	t.Parallel()
	w := newWatch()
	if w.start(strings.NewReader("rest of the input\n")) != w {
		t.Fatal("start returned another watch")
	}
	<-w.done
	if w.err != nil {
		t.Fatalf("end of input reported %v", w.err)
	}
	later := iotest.ErrReader(errors.New("read by a second start"))
	w.start(later)
	if w.err != nil {
		t.Fatalf("a second start read its input: %v", w.err)
	}
}

func TestStopContextEndsAtTheEndOfInput(t *testing.T) {
	t.Parallel()
	failure := errors.New("device gone")
	for _, test := range []struct {
		name  string
		input io.Reader
		cause error
	}{
		{"end", strings.NewReader("line\n"), nil},
		{"error", iotest.ErrReader(failure), failure},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := stopContext(newWatch().start(test.input))
			defer stop()
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
				t.Fatal("the end of input did not stop the command")
			}
			if got := stopCause(ctx); !errors.Is(got, test.cause) || (test.cause == nil) != (got == nil) {
				t.Fatalf("cause %v, want %v", got, test.cause)
			}
		})
	}
}

func TestStopReturnsWhileInputBlocks(t *testing.T) {
	t.Parallel()
	blocked, writer := io.Pipe()
	defer writer.Close()
	ctx, stop := stopContext(newWatch().start(blocked))
	stopped := make(chan struct{})
	go func() {
		stop()
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("stop waited for a blocked read")
	}
	if !errors.Is(context.Cause(ctx), context.Canceled) || stopCause(ctx) != nil {
		t.Fatalf("a stop reported %v", context.Cause(ctx))
	}
}
