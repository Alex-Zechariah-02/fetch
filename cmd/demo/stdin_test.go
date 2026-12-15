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
	"testing/synctest"
	"time"
)

func newWatch() *watch {
	return &watch{stopped: stopped{done: make(chan struct{})}}
}

// counter counts the bytes read through it.
type counter struct {
	from  io.Reader
	bytes int
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.from.Read(p)
	c.bytes += n
	return n, err
}

func TestWatchReadsToTheEndOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		input, writer := io.Pipe()
		first := &counter{from: input}
		w := newWatch()
		if w.start(first) != w {
			t.Fatal("start returned another watch")
		}
		second := &counter{from: strings.NewReader("read by a second start")}
		w.start(second)
		line := "rest of the input\n"
		if _, err := writer.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case <-w.done:
			t.Fatal("the watch ended before its input ended")
		default:
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case <-w.done:
		default:
			t.Fatal("the watch did not end at the end of its input")
		}
		if w.err != nil || first.bytes != len(line) || second.bytes != 0 {
			t.Fatalf("err %v, first read %d bytes, second %d", w.err, first.bytes, second.bytes)
		}
	})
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
