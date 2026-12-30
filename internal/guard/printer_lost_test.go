// The count of lost lines leaves with the next line in the same write, and
// only a write that succeeded takes from it.

package guard

import (
	"fmt"
	"testing"
	"time"
)

func TestLostCountGoesWithTheNextLine(t *testing.T) {
	t.Parallel()
	s := &stuck{got: make(chan string), end: make(chan struct{})}
	p := &printer{out: s}
	p.line("held")
	if text := s.held(t); text != "held\n" {
		t.Fatalf("the line came as %q", text)
	}
	next := 0
	kept := make([]string, 0, 3*len(p.ring))
	add := func() {
		p.line("line %d", next)
		kept = append(kept, fmt.Sprintf("line %d\n", next))
		next++
	}
	drop := func() {
		p.line("line %d", next)
		next++
	}
	for range len(p.ring) {
		add()
	}
	drop()
	// Longer than the ring, so a count that waits for an empty ring never comes.
	rounds := 2 * len(p.ring)
	for i := range rounds {
		s.end <- struct{}{}
		if text, want := s.held(t), kept[i]+"1 lines lost\n"; text != want {
			t.Fatalf("write %d is %q, want %q", i, text, want)
		}
		add()
		drop()
	}
	s.end <- struct{}{}
	if text, want := s.took(t), kept[rounds]+"1 lines lost\n"; text != want {
		t.Fatalf("the last count came as %q, want %q", text, want)
	}
	for i := rounds + 1; i < len(kept); i++ {
		if text := s.took(t); text != kept[i] {
			t.Fatalf("write %d is %q, want %q", i, text, kept[i])
		}
	}
	p.flush(10 * time.Second)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lost != 0 {
		t.Fatalf("lost is %d after every count went out", p.lost)
	}
}

func TestFailedOutputKeepsTheCount(t *testing.T) {
	t.Parallel()
	s := &stuck{got: make(chan string), end: make(chan struct{})}
	p := &printer{out: s}
	p.line("held")
	if text := s.held(t); text != "held\n" {
		t.Fatalf("the line came as %q", text)
	}
	for i := range len(p.ring) + 6 {
		p.line("line %d", i)
	}
	s.end <- struct{}{}
	if text, want := s.held(t), "line 0\n6 lines lost\n"; text != want {
		t.Fatalf("the first count came as %q, want %q", text, want)
	}
	s.err = errStuck
	s.end <- struct{}{}
	// The failed line is lost too.
	if text, want := s.held(t), "line 1\n7 lines lost\n"; text != want {
		t.Fatalf("after the failure came %q, want %q", text, want)
	}
	s.err = nil
	s.end <- struct{}{}
	if text, want := s.held(t), "line 2\n"; text != want {
		t.Fatalf("after the count came %q, want %q", text, want)
	}
	s.end <- struct{}{}
	for range len(p.ring) - 3 {
		s.took(t)
	}
	p.flush(10 * time.Second)
}
