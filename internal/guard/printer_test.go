// The printer never lets a caller wait for the output: a full ring drops
// and counts, equal lines are counted, a long line is cut at a rune border,
// Flush keeps its bound and a failed output keeps the count of lost lines.

package guard

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// stuck is a writer that shows each line on got and ends the write on end,
// so the test holds the output the way a reader that is not there would.
// With err the write fails once it is let go.
type stuck struct {
	got chan string
	end chan struct{}
	err error
}

func (s *stuck) Write(b []byte) (int, error) {
	s.got <- string(b)
	<-s.end
	if s.err != nil {
		return 0, s.err
	}
	return len(b), nil
}

// held reads the line whose write is under way and leaves it held.
func (s *stuck) held(t *testing.T) string {
	t.Helper()
	select {
	case text := <-s.got:
		return text
	case <-time.After(10 * time.Second):
		t.Fatal("the printer wrote nothing")
		return ""
	}
}

// took reads the line whose write is under way and lets the write return.
func (s *stuck) took(t *testing.T) string {
	text := s.held(t)
	s.end <- struct{}{}
	return text
}

func TestPrinterDropsAndCountsAFullRing(t *testing.T) {
	t.Parallel()
	s := &stuck{got: make(chan string), end: make(chan struct{})}
	p := &printer{out: s}
	for i := range 70 {
		p.line("line %d", i)
	}
	// Whether the write under way left the ring before it filled decides
	// between 5 and 6 drops; every one of the 70 must be accounted for.
	lines := 0
	lost := 0
	for lines+lost < 70 {
		text := s.took(t)
		count, ok := strings.CutPrefix(text, fmt.Sprintf("line %d\n", lines))
		if !ok {
			t.Fatalf("line %d came as %q", lines, text)
		}
		lines++
		if count == "" {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(count, "%d lines lost\n", &n); err != nil {
			t.Fatalf("after line %d came %q", lines-1, count)
		}
		lost += n
	}
	if lines < 64 || lines+lost != 70 {
		t.Fatalf("%d lines out and %d lost: want at least 64 out and all 70 accounted", lines, lost)
	}
	p.flush(10 * time.Second)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lost != 0 {
		t.Fatalf("lost is %d after the report went out", p.lost)
	}
}

func TestPrinterCountsEqualLines(t *testing.T) {
	t.Parallel()
	s := &stuck{got: make(chan string), end: make(chan struct{})}
	p := &printer{out: s}
	for range 5 {
		p.line("same")
	}
	p.line("other")
	for _, want := range []string{"same\n", "last line repeated 4 times\n", "other\n"} {
		if text := s.took(t); text != want {
			t.Fatalf("the line came as %q, want %q", text, want)
		}
	}
}

// The log's writer goes on while nobody reads stderr.
// Serial: the test swaps the package printer.
func TestLogGoesOnWithStderrHeld(t *testing.T) {
	t.Setenv("GUARD_CAPTURE_STDERR", "1")
	s := &stuck{got: make(chan string, 1), end: make(chan struct{})}
	lines := stderr
	stderr = &printer{out: s}
	defer func() { stderr = lines }()
	defer close(s.end)
	l := newLog(filepath.Join(t.TempDir(), LogFile("orders")), logSettings(Storage{Refuse: true}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 3 {
			l.unlisted = false
			l.noteUnlisted(fmt.Errorf("cause %d", i))
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the log waits for a reader of stderr")
	}
	if text := s.held(t); !strings.Contains(text, "cause 0") {
		t.Fatalf("the first line came as %q", text)
	}
}

// A line that keeps coming is reported again after a minute, with its count.
func TestPrinterReportsALineThatKeepsComing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var out strings.Builder
		p := &printer{out: &out}
		for range 2*60 + 1 {
			p.line("same")
			<-time.After(time.Second)
		}
		synctest.Wait()
		if want := "same\nlast line repeated 60 times\nlast line repeated 60 times\n"; out.String() != want {
			t.Fatalf("two minutes printed %q, want %q", out.String(), want)
		}
	})
}

// A stop does not wait for the minute: Flush lets the repeat count out.
func TestPrinterFlushReportsTheRepeats(t *testing.T) {
	t.Parallel()
	s := &stuck{got: make(chan string), end: make(chan struct{})}
	p := &printer{out: s}
	for range 3 {
		p.line("same")
	}
	if text := s.took(t); text != "same\n" {
		t.Fatalf("the line came as %q", text)
	}
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		p.flush(10 * time.Second)
	}()
	if text := s.took(t); text != "last line repeated 2 times\n" {
		t.Fatalf("the repeat count came as %q", text)
	}
	<-flushed
}

func TestPrinterCutsALongLineAtARuneBorder(t *testing.T) {
	t.Parallel()
	s := &stuck{got: make(chan string), end: make(chan struct{})}
	p := &printer{out: s}
	p.line("%s", strings.Repeat("a", 1023)+"ébc")
	want := strings.Repeat("a", 1023) + "\n"
	if text := s.took(t); text != want {
		t.Fatalf("the line is %d bytes, want %d", len(text), len(want))
	}
}

func TestPrinterFlushKeepsItsBound(t *testing.T) {
	t.Parallel()
	s := &stuck{got: make(chan string), end: make(chan struct{})}
	p := &printer{out: s}
	p.line("held")
	if text := s.held(t); text != "held\n" {
		t.Fatalf("the line came as %q", text)
	}
	t.Cleanup(func() { s.end <- struct{}{} })
	start := time.Now()
	p.flush(50 * time.Millisecond)
	if d := time.Since(start); d >= time.Second {
		t.Fatalf("Flush took %v with the write held", d)
	}
	waits := p.idle
	if p.flush(time.Millisecond); p.idle != waits {
		t.Error("each flush behind a held write leaves a wait of its own")
	}
}

var errStuck = errors.New("the reader is gone")

func TestPrinterKeepsTheLostCountAfterAFailedOutput(t *testing.T) {
	t.Parallel()
	s := &stuck{got: make(chan string), end: make(chan struct{}), err: errStuck}
	p := &printer{out: s}
	p.line("first")
	if text := s.held(t); text != "first\n" {
		t.Fatalf("the line came as %q", text)
	}
	for i := range 69 {
		p.line("line %d", i)
	}
	s.end <- struct{}{}
	for i := range 64 {
		want := fmt.Sprintf("line %d\n%d lines lost\n", i, 6+i)
		if text := s.took(t); text != want {
			t.Fatalf("line %d came as %q, want %q", i, text, want)
		}
	}
	// The first line and the 64 of the ring failed too.
	if text := s.took(t); text != "70 lines lost\n" {
		t.Fatalf("the loss report is %q, want %q", text, "70 lines lost\n")
	}
	p.flush(50 * time.Millisecond)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lost != 70 {
		t.Fatalf("lost is %d, want the 65 failed and 5 dropped lines still counted", p.lost)
	}
}

// failing refuses the first writes and keeps the later ones.
type failing struct {
	left int
	text strings.Builder
}

func (f *failing) Write(b []byte) (int, error) {
	if f.left > 0 {
		f.left--
		return 0, errStuck
	}
	return f.text.Write(b)
}

func TestPrinterReportsALineWhoseOutputFailed(t *testing.T) {
	t.Parallel()
	out := &failing{left: 2} // the line and the first report of its loss
	p := &printer{out: out}
	p.line("gone")
	p.flush(time.Minute)
	p.line("next")
	p.flush(time.Minute)
	if got, want := out.text.String(), "next\n1 lines lost\n"; got != want {
		t.Fatalf("printed %q, want %q", got, want)
	}
}

func TestPrinterFlushReportsRepeatsBehindAFullRing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &stuck{got: make(chan string), end: make(chan struct{})}
		p := &printer{out: s}
		p.line("held")
		if text := s.held(t); text != "held\n" {
			t.Fatalf("the line came as %q", text)
		}
		for i := range len(p.ring) {
			p.line("line %d", i)
		}
		p.line("line %d", len(p.ring)-1)
		go p.flush(time.Minute)
		synctest.Wait()
		s.end <- struct{}{}
		for range len(p.ring) {
			s.took(t)
		}
		if text, want := s.took(t), "last line repeated 1 times\n"; text != want {
			t.Fatalf("after the lines came %q, want %q", text, want)
		}
	})
}
