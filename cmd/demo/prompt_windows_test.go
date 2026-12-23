// Ctrl+C typed at a prompt on a Windows console: the prompt reports the stop,
// not the end of input the console answers first, and the console shows typed
// text again. The keys reach the console through a pseudo console.

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// promptRounds repeats the Ctrl+C: in some rounds the signal comes before the
// end of input, and those cannot show a prompt that reports the end instead.
const promptRounds = 5

// TestChildPromptsOnAConsole is the child of TestCtrlCEndsAConsolePrompt when
// run with the argument console-prompt; otherwise it does nothing. Its second
// argument is the address it reports to, for each round: ready once the prompt
// reads, then stopped or the failure.
func TestChildPromptsOnAConsole(t *testing.T) {
	if flag.Arg(0) != "console-prompt" {
		return
	}
	parent, err := net.DialTimeout("tcp", flag.Arg(1), promptBound)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	for range promptRounds {
		failure := consolePrompt(parent)
		text := "stopped\n"
		if failure != nil {
			text = failure.Error()
		}
		if _, err := io.WriteString(parent, text); err != nil {
			t.Fatal(err)
		}
		if failure != nil {
			return
		}
	}
}

func consolePrompt(parent io.Writer) error {
	// A parent that ignores Ctrl+C passes that on to every process below it.
	if done, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler").Call(0, 0); done == 0 {
		return err
	}
	console, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer console.Close()
	input := newWatched(console)
	os.Stdin, stdinLines = console, bufio.NewReader(input)
	var before, during, after uint32
	if err := windows.GetConsoleMode(windows.Handle(console.Fd()), &before); err != nil {
		return err
	}
	result := make(chan error, 1)
	go func() {
		_, err := readSecretLine(context.Background(), "")
		result <- err
	}()
	select {
	case <-input.asked:
	case err := <-result:
		return errors.Join(errors.New("the prompt ended before its read"), err)
	case <-time.After(promptBound):
		return errors.New("the prompt never read its input")
	}
	if err := awaitRead(windows.Handle(console.Fd())); err != nil {
		return err
	}
	if err := windows.GetConsoleMode(windows.Handle(console.Fd()), &during); err != nil {
		return err
	}
	if _, err := io.WriteString(parent, "ready\n"); err != nil {
		return err
	}
	select {
	case err = <-result:
	case <-time.After(promptBound):
		return errors.New("still waiting at the prompt")
	}
	if !errors.Is(err, errStopped) {
		return errors.Join(errors.New("the prompt did not report the Ctrl+C as a stop"), err)
	}
	if err := windows.GetConsoleMode(windows.Handle(console.Fd()), &after); err != nil {
		return err
	}
	if during != before&^windows.ENABLE_ECHO_INPUT || during == before || after != before {
		return fmt.Errorf("console mode %#x, at the prompt %#x, then %#x", before, during, after)
	}
	return nil
}

// awaitRead returns once a line read waits on console: only such a read takes
// the focus event, which it ignores, out of the console's input.
func awaitRead(console windows.Handle) error {
	focus := struct {
		kind uint16
		_    uint16
		data [4]uint32
	}{kind: 0x10} // FOCUS_EVENT in an INPUT_RECORD
	var written uint32
	if done, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("WriteConsoleInputW").Call(uintptr(console), uintptr(unsafe.Pointer(&focus)), 1, uintptr(unsafe.Pointer(&written))); done == 0 {
		return err
	}
	bound := time.After(promptBound)
	check := time.NewTicker(time.Millisecond)
	defer check.Stop()
	for {
		var waiting uint32
		if err := windows.GetNumberOfConsoleInputEvents(console, &waiting); err != nil {
			return err
		}
		if waiting == 0 {
			return nil
		}
		select {
		case <-check.C:
		case <-bound:
			return errors.New("no read took the console's input")
		}
	}
}

func TestCtrlCEndsAConsolePrompt(t *testing.T) {
	t.Parallel()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	keyboard, process := startConsole(t, binary, "-test.run=^TestChildPromptsOnAConsole$", "--", "console-prompt", listener.Addr().String())
	if err := listener.SetDeadline(time.Now().Add(promptBound)); err != nil {
		t.Fatal(err)
	}
	connection, err := listener.Accept()
	if err != nil {
		t.Fatalf("the child never connected: %v", err)
	}
	defer connection.Close()
	// Twice the child's own bound, so the child's report comes first.
	if err := connection.SetDeadline(time.Now().Add(2 * promptBound)); err != nil {
		t.Fatal(err)
	}
	report := bufio.NewReader(connection)
	for range promptRounds {
		if line, err := report.ReadString('\n'); err != nil || line != "ready\n" {
			t.Fatalf("the child reported %q (%v) before its prompt", line, err)
		}
		// Byte 3 is Ctrl+C as a terminal sends it.
		if _, err := keyboard.Write([]byte{3}); err != nil {
			t.Fatal(err)
		}
		if line, err := report.ReadString('\n'); err != nil || line != "stopped\n" {
			// A failure can hold several lines, and the child ends after it.
			rest, restErr := io.ReadAll(report)
			t.Fatalf("the child reported %q (%v)", line+string(rest), errors.Join(err, restErr))
		}
	}
	if event, err := windows.WaitForSingleObject(process, uint32(2*promptBound/time.Millisecond)); event != windows.WAIT_OBJECT_0 {
		t.Fatalf("the child never exited: %#x %v", event, err)
	}
}

// startConsole runs a command on a new pseudo console and returns the side
// that types into it and the process, which the test's end kills.
func startConsole(t *testing.T, command ...string) (keyboard *os.File, process windows.Handle) {
	t.Helper()
	input, keyboard, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { keyboard.Close() })
	defer input.Close()
	screen, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	drained := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, screen)
		drained <- errors.Join(err, screen.Close())
	}()
	var console windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: 80, Y: 25}, windows.Handle(input.Fd()), windows.Handle(output.Fd()), 0, &console); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		windows.ClosePseudoConsole(console)
		if err := <-drained; err != nil {
			t.Errorf("the console's screen: %v", err)
		}
	})
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	defer attributes.Delete()
	// The attribute's value is the console handle itself, not its address.
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console)); err != nil {
		t.Fatal(err)
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attributes.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	// Empty standard handles, or the child would get this process's.
	startup.Flags = windows.STARTF_USESTDHANDLES
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(command))
	if err != nil {
		t.Fatal(err)
	}
	var child windows.ProcessInformation
	if err := windows.CreateProcess(nil, line, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT, nil, nil, &startup.StartupInfo, &child); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Refused once the child has exited, which is the usual end, so only a child that still runs is a failure.
		refusal := windows.TerminateProcess(child.Process, 1)
		if event, err := windows.WaitForSingleObject(child.Process, uint32(promptBound/time.Millisecond)); event != windows.WAIT_OBJECT_0 {
			t.Errorf("the child still runs: %v", errors.Join(refusal, err))
		}
		if err := windows.CloseHandle(child.Process); err != nil {
			t.Error(err)
		}
	})
	if err := windows.CloseHandle(child.Thread); err != nil {
		t.Fatal(err)
	}
	return keyboard, child.Process
}
