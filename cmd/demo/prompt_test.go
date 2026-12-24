// A stop at a password prompt: the prompt ends while its read is still
// blocked, and demo up then returns the run's own result.

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// promptBound fails a test whose prompt never ends, instead of hanging it.
const promptBound = 20 * time.Second

// watched is an input whose asked closes at its first read, which a prompt
// starts only after it hid the input.
type watched struct {
	io.Reader
	asked chan struct{}
	once  sync.Once
}

// newSilent is an input that never answers.
func newSilent(t *testing.T) *watched {
	t.Helper()
	blocked, writer := io.Pipe()
	t.Cleanup(func() { writer.Close() })
	return newWatched(blocked)
}

func newWatched(input io.Reader) *watched {
	return &watched{Reader: input, asked: make(chan struct{})}
}

func (w *watched) Read(p []byte) (int, error) {
	w.once.Do(func() { close(w.asked) })
	return w.Reader.Read(p)
}

// ended is the error a prompt or command sent to result, within promptBound.
func ended(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(promptBound):
		t.Fatal("still waiting at the prompt")
		return nil
	}
}

// promptedUp starts demo up with run as its children. Its gateway already has
// a policy no launch confirmed, so up asks input for the password. It
// replaces the process-wide Admin API address and standard input.
func promptedUp(t *testing.T, input io.Reader, run func(ctx context.Context) error) <-chan error {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		encodeAnswer(t, w, map[string]string{"state": "normal"})
	}))
	t.Cleanup(server.Close)
	listen, lines := resolved.admin, stdinLines
	t.Cleanup(func() { resolved.admin, stdinLines = listen, lines })
	resolved.admin = strings.TrimPrefix(server.URL, "http://")
	stdinLines = bufio.NewReader(input)
	apiward := t.TempDir()
	if err := os.MkdirAll(filepath.Join(apiward, "cmd", "apiward"), 0o700); err != nil {
		t.Fatal(err)
	}
	password := strings.Repeat("a", minPassword) + "\n"
	host := gatewayHost{
		state: filepath.Join(t.TempDir(), "state"),
		input: bufio.NewReader(strings.NewReader(password + password)),
		build: func(sources) (builtPrograms, error) { return builtPrograms{}, nil },
		create: func(_ context.Context, _ builtPrograms, out io.Writer) error {
			_, err := fmt.Fprintln(out, enrolmentLine+" valid: secret")
			return err
		},
		run: func(ctx context.Context, _ builtPrograms, ready func()) error {
			ready()
			return run(ctx)
		},
	}
	result := make(chan error, 1)
	go func() { result <- host.up(apiward, false, false) }()
	return result
}

func TestUpReturnsAChildFailureDuringThePrompt(t *testing.T) {
	// Serial: promptedUp replaces process-wide settings.
	input := newSilent(t)
	failure := errors.New("the gateway exited")
	err := ended(t, promptedUp(t, input, func(context.Context) error {
		<-input.asked
		return failure
	}))
	if !errors.Is(err, failure) || errors.Is(err, context.Canceled) {
		t.Fatalf("up returned %v, want only %v", err, failure)
	}
}

func TestUpEndsWhenInputEndsAtThePrompt(t *testing.T) {
	// Serial: promptedUp replaces process-wide settings.
	err := ended(t, promptedUp(t, strings.NewReader(""), func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}))
	if !errors.Is(err, io.EOF) {
		t.Fatalf("up returned %v, want %v", err, io.EOF)
	}
}

func TestPromptEndsWithItsContext(t *testing.T) {
	t.Parallel()
	input := newSilent(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := choosePasswordFrom(ctx, bufio.NewReader(input))
		result <- err
	}()
	select {
	case <-input.asked:
	case <-time.After(promptBound):
		t.Fatal("the prompt never read its input")
	}
	cancel()
	if err := ended(t, result); !errors.Is(err, errStopped) {
		t.Fatalf("a stopped prompt returned %v, want %v", err, errStopped)
	}
}
