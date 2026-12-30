// Demo events prints the gateway's request events from the active audit
// file: the folder's entries are checked for links before the file is
// opened, then matching records print oldest first. The gateway writes its
// records in batches and ends each with an audit.chain record, so an event
// counts once that record of its run follows. No digest is checked here:
// "apiward audit verify" does that.

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// auditLines splits the audit file into lines. On Linux the gateway fills its
// active file with zero bytes ahead of the records; no record holds a zero
// byte, so a zero byte ends a line and a run of them is skipped. A line keeps its
// newline: one without it is still being written, or was cut.
func auditLines(data []byte, atEOF bool) (int, []byte, error) {
	i := bytes.IndexAny(data, "\n\x00")
	if i < 0 {
		return bufio.ScanLines(data, atEOF)
	}
	if data[i] == '\n' {
		return i + 1, data[:i+1], nil
	}
	if i > 0 {
		return i, data[:i], nil
	}
	return len(data) - len(bytes.TrimLeft(data, "\x00")), nil, nil
}

// maxLast bounds the events demo events keeps in memory: about a day of
// demo traffic, each kept as its eleven printed fields (well under 1 KiB). A
// batch without its end holds at most as many again.
const maxLast = 10000

const (
	// chainKind ends each batch.
	chainKind = "audit.chain"
	// lastUnchained is the newest audit schema with logs without audit.chain records.
	lastUnchained = 8
)

type lastError struct{ min, max int }

func (e *lastError) Error() string {
	return fmt.Sprintf("-last must be %d to %d", e.min, e.max)
}

// event is the part of an audit record demo events reads; each field keeps
// its JSON text, so a number prints as the gateway wrote it.
type event struct {
	Time       json.RawMessage `json:"time"`
	Kind       string          `json:"kind"`
	Stage      json.RawMessage `json:"stage"`
	Decision   json.RawMessage `json:"decision"`
	Status     json.RawMessage `json:"status"`
	Error      json.RawMessage `json:"error"`
	Reason     json.RawMessage `json:"reason"`
	Subject    json.RawMessage `json:"subject"`
	Operation  json.RawMessage `json:"operation"`
	Generation json.RawMessage `json:"generation"`
	RequestID  string          `json:"request_id"`
}

// auditRecord is an event with its place in the audit file's batches.
type auditRecord struct {
	Schema int    `json:"schema"`
	ID     string `json:"event_id"` // the run, "-" and the record's number
	event
}

// ring keeps the last limit events, or every one when limit is 0.
type ring struct {
	events      []event
	limit, next int
}

func (r *ring) add(e event) {
	if r.limit == 0 || len(r.events) < r.limit {
		r.events = append(r.events, e)
		return
	}
	r.events[r.next] = e
	r.next = (r.next + 1) % r.limit
}

// all yields the events kept, oldest first.
func (r *ring) all(yield func(event) bool) {
	for i := range r.events {
		if !yield(r.events[(r.next+i)%len(r.events)]) {
			return
		}
	}
}

// history keeps the matching events of complete batches. Those of the batch being
// read wait in open until its audit.chain record.
type history struct {
	shown, open ring
	run         string // of the batch in open
	waiting     int    // the events that open has taken, also those it no longer keeps
	left        int    // the events whose batch has no end
}

// take adds the next record of the file, which counts as an event when matched.
func (h *history) take(r auditRecord, matched bool) {
	if run, _, _ := strings.Cut(r.ID, "-"); run != h.run {
		h.abandon()
		h.run = run
	}
	switch {
	case r.Kind == chainKind:
		for e := range h.open.all {
			h.shown.add(e)
		}
		h.clear()
	case !matched:
	case r.Schema <= lastUnchained:
		h.shown.add(r.event)
	default:
		h.open.add(r.event)
		h.waiting++
	}
}

// abandon leaves out the open batch: its run or the file ended before it did.
func (h *history) abandon() {
	h.left += h.waiting
	h.clear()
}

func (h *history) clear() {
	h.open.events, h.open.next, h.waiting = h.open.events[:0], 0, 0
}

// line is the event as name=value pairs, leaving out absent and empty fields.
func (e event) line() string {
	kind := marshal(e.Kind)
	request := marshal(e.RequestID)
	values := []struct {
		name string
		raw  json.RawMessage
	}{
		{"time", e.Time}, {"kind", kind}, {"stage", e.Stage}, {"decision", e.Decision}, {"status", e.Status}, {"error", e.Error},
		{"reason", e.Reason}, {"subject", e.Subject}, {"operation", e.Operation}, {"generation", e.Generation}, {"request_id", request},
	}
	var fields []string
	for _, field := range values {
		raw := field.raw
		var text, value string
		if len(raw) >= 2 && raw[0] == '"' && json.Unmarshal(raw, &text) == nil {
			value = text
		} else {
			value = string(raw)
		}
		if len(raw) == 0 || value == "" {
			continue
		}
		fields = append(fields, field.name+"="+value)
	}
	return strings.Join(fields, " ")
}

// events prints the gateway's request events from the audit file to out,
// oldest first: every event of one request, or the last N; notes on what was
// searched go to diagnostics.
func events(args []string, out, diagnostics io.Writer) (err error) {
	set := flag.NewFlagSet("events", flag.ContinueOnError)
	requestID := set.String("request", "", "request id shown by the website")
	// Twenty fills a screen of events; the range check below keeps the value to maxLast.
	last := set.Int("last", 20, "number of events to print without -request")
	dir, err := parse(set, args)
	if err != nil {
		return err
	}
	if *last < 1 || *last > maxLast {
		return &lastError{min: 1, max: maxLast}
	}
	if err = checkFiles(dir); err != nil {
		return err
	}
	file, err := os.Open(filepath.Join(dir, auditFile))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()

	// Without -request only the last N matching events are kept, so the memory
	// used does not grow with the audit file.
	limit := *last
	if *requestID != "" {
		limit = 0
	}
	found := history{shown: ring{limit: limit}, open: ring{limit: limit}}
	malformed := 0
	scanner := bufio.NewScanner(file)
	// Audit records are small; the 1 MiB maximum bounds one record and a longer line ends the scan.
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	scanner.Split(auditLines)
	for scanner.Scan() {
		var record auditRecord
		if !bytes.HasSuffix(scanner.Bytes(), []byte("\n")) || json.Unmarshal(scanner.Bytes(), &record) != nil {
			malformed++
			continue // a malformed record or an incomplete tail
		}
		found.take(record, strings.HasPrefix(record.Kind, "request.") && (*requestID == "" || record.RequestID == *requestID))
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	found.abandon()
	write := func(w io.Writer, s string) {
		_, writeErr := fmt.Fprintln(w, s)
		err = errors.Join(err, writeErr)
	}
	for e := range found.shown.all {
		write(out, e.line())
	}
	write(diagnostics, "events: searched only the active audit file; retained rotated files were not searched")
	if malformed > 0 {
		write(diagnostics, fmt.Sprintf("events: skipped %d malformed or partial records", malformed))
	}
	if found.left > 0 {
		write(diagnostics, fmt.Sprintf("events: left out %d events of batches without their audit.chain record: the gateway was still writing, or stopped before it", found.left))
	}
	if len(found.shown.events) == 0 {
		write(diagnostics, "events: no matching records in the active file; this does not establish non-arrival")
	}
	return err
}
