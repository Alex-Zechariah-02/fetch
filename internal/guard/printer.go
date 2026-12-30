// The package's own printer: line puts a report on a ring of 64 lines and
// returns at once, and a goroutine that lives only while lines wait writes
// them to os.Stderr, so a caller never waits on a reader that is not there. A
// line equal to the last is counted; the count goes out with the next
// different line, with Flush or with the first repeat after a minute. A line
// that a full ring drops, or whose output fails, is counted. That count goes
// out in one write with the next line, or alone once the ring is empty, and is
// forgotten only once its output succeeded.

package guard

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	lineLimit   = 1024
	repeatPause = time.Minute
)

// stderr is the one package printer.
var stderr = &printer{out: os.Stderr}

// Report formats one line for stderr and returns at once.
func Report(format string, args ...any) {
	stderr.line(format, args...)
}

// Flush returns when all lines are out or after d has passed.
func Flush(d time.Duration) {
	stderr.flush(d)
}

// printer writes lines to out on a goroutine of its own, so out may block
// forever without a caller waiting.
type printer struct {
	mu    sync.Mutex
	out   io.Writer
	ring  [64]string
	head  int           // the slot of the oldest line
	size  int           // lines in the ring
	lost  int           // lines dropped from a full ring, not reported yet
	last  string        // the line last taken; equals of it are counted
	again int           // equals of last, not reported yet
	due   time.Time     // the first equal of last after it reports the count
	busy  bool          // drain runs
	idle  chan struct{} // closed when drain ends; nil while no flush waits
}

// line formats the text, cuts it to lineLimit bytes at a rune border and puts
// it on the ring.
func (p *printer) line(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	if len(text) > lineLimit {
		end := lineLimit
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		text = text[:end]
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if text == p.last && text != "" {
		p.again++
		if now.Before(p.due) {
			return
		}
		p.repeats()
	} else {
		p.repeats()
		if p.push(text) {
			p.last = text
		}
	}
	p.due = now.Add(repeatPause)
	p.start()
}

// repeats puts the count of the equal lines on the ring; it stays owed while
// the ring is full. The caller holds mu.
func (p *printer) repeats() {
	if p.again > 0 && p.size < len(p.ring) {
		p.push(fmt.Sprintf("last line repeated %d times", p.again))
		p.again = 0
	}
}

// push appends text to the ring, or counts it as lost when the ring is full.
// The caller holds mu.
func (p *printer) push(text string) bool {
	if p.size == len(p.ring) {
		p.lost++
		return false
	}
	p.ring[(p.head+p.size)%len(p.ring)] = text
	p.size++
	return true
}

// start runs drain unless it runs already; the caller holds mu.
func (p *printer) start() {
	if !p.busy {
		p.busy = true
		go p.drain()
	}
}

// drain writes the lines, oldest first, each with the number of lost lines not
// reported yet, and ends once nothing is left. That number goes alone when no
// line is left to carry it; once that fails, it waits for the next line.
func (p *printer) drain() {
	p.mu.Lock()
	defer p.mu.Unlock()
	failed := false
	for {
		var text string
		line := p.size > 0
		switch {
		case line:
			text = p.ring[p.head] + "\n"
			p.ring[p.head] = ""
			p.head = (p.head + 1) % len(p.ring)
			p.size--
		case p.lost > 0 && !failed: // the count goes alone
		case p.again > 0 && p.idle != nil:
			p.repeats() // a flush found the ring full
			continue
		default:
			p.busy = false
			if p.idle != nil {
				close(p.idle)
				p.idle = nil
			}
			return
		}
		lost := p.lost
		if lost > 0 {
			text += fmt.Sprintf("%d lines lost\n", lost)
		}
		p.mu.Unlock()
		_, err := io.WriteString(p.out, text)
		p.mu.Lock()
		switch {
		case err == nil:
			p.lost -= lost
		case line:
			p.lost++
		default:
			failed = true
		}
	}
}

// flush lets a repeat count out and returns once drain has ended, or once d
// has passed.
func (p *printer) flush(d time.Duration) {
	p.mu.Lock()
	p.repeats()
	if p.idle == nil {
		p.idle = make(chan struct{})
	}
	done := p.idle
	p.start()
	p.mu.Unlock()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}
