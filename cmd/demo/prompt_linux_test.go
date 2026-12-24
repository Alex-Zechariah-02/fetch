// A stop signal at a prompt on Linux: demo up ends as at any other stop, and
// the terminal shows typed text again after a stopped and an answered prompt.

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func terminate(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
}

func TestUpStopsOnASignalDuringThePrompt(t *testing.T) {
	// Serial: promptedUp replaces process-wide settings, and the signal reaches the whole process.
	input := newSilent(t)
	result := promptedUp(t, input, func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	})
	select {
	case <-input.asked:
	case err := <-result:
		t.Fatalf("up returned %v before the prompt", err)
	case <-time.After(promptBound):
		t.Fatal("up never asked for the password")
	}
	terminate(t)
	if err := ended(t, result); err != nil {
		t.Fatalf("a stop at the prompt returned %v", err)
	}
}

// openTerminal makes a new pseudo terminal standard input and returns the side
// that types into it and the input that prompts read.
func openTerminal(t *testing.T) (keyboard *os.File, input *watched) {
	t.Helper()
	keyboard, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { keyboard.Close() })
	if err := unix.IoctlSetPointerInt(int(keyboard.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetUint32(int(keyboard.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	stdin, lines := os.Stdin, stdinLines
	// The terminal stays open: a stopped prompt's read still holds it.
	t.Cleanup(func() { os.Stdin, stdinLines = stdin, lines })
	input = newWatched(terminal)
	os.Stdin, stdinLines = terminal, bufio.NewReader(input)
	return keyboard, input
}

func echoes(t *testing.T) bool {
	t.Helper()
	mode, err := unix.IoctlGetTermios(int(os.Stdin.Fd()), readTermios)
	if err != nil {
		t.Fatal(err)
	}
	return mode.Lflag&unix.ECHO != 0
}

func TestPromptRestoresTheTerminal(t *testing.T) {
	// Serial: each case replaces standard input, and the signal reaches the whole process.
	for _, test := range []struct {
		name string
		end  func(t *testing.T, keyboard *os.File)
		line string
		err  error
	}{
		{"stopped", func(t *testing.T, _ *os.File) { terminate(t) }, "", errStopped},
		{"answered", func(t *testing.T, keyboard *os.File) {
			if _, err := keyboard.WriteString("secret\n"); err != nil {
				t.Fatal(err)
			}
		}, "secret", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			keyboard, input := openTerminal(t)
			if !echoes(t) {
				t.Fatal("a new terminal does not echo")
			}
			line := ""
			result := make(chan error, 1)
			go func() {
				var err error
				line, err = readSecretLine(context.Background(), "")
				result <- err
			}()
			select {
			case <-input.asked:
			case err := <-result:
				t.Fatalf("the prompt returned %v before its read", err)
			case <-time.After(promptBound):
				t.Fatal("the prompt never read its input")
			}
			if echoes(t) {
				t.Fatal("the prompt did not hide the input")
			}
			test.end(t, keyboard)
			if err := ended(t, result); !errors.Is(err, test.err) || line != test.line {
				t.Fatalf("the prompt returned %q and %v, want %q and %v", line, err, test.line, test.err)
			}
			if !echoes(t) {
				t.Fatal("the terminal does not echo after the prompt")
			}
		})
	}
}

func TestPromptReportsAnUnrestoredTerminal(t *testing.T) {
	// Serial: openTerminal replaces standard input.
	keyboard, _ := openTerminal(t)
	// Reads never end, so only the stop ends the prompt.
	input := newSilent(t)
	stdinLines = bufio.NewReader(input)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := readSecretLine(ctx, "")
		result <- err
	}()
	select {
	case <-input.asked:
	case <-time.After(promptBound):
		t.Fatal("the prompt never read its input")
	}
	// A terminal whose other side is gone refuses every mode.
	if err := keyboard.Close(); err != nil {
		t.Fatal(err)
	}
	cancel()
	err := ended(t, result)
	if !errors.Is(err, unix.EIO) || errors.Is(err, context.Canceled) {
		t.Fatalf("the prompt returned %v, want only %v", err, unix.EIO)
	}
}
