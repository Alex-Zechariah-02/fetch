// Demo events prints the gateway's request events from the active audit
// file: the folder's entries are checked for links before the file is
// opened, then matching records print oldest first.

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
// byte, so a zero byte ends a line and a run of them is skipped.
func auditLines(data []byte, atEOF bool) (int, []byte, error) {
	i := bytes.IndexAny(data, "\n\x00")
	if i < 0 {
		return bufio.ScanLines(data, atEOF)
	}
	if data[i] == '\n' {
		return i + 1, data[:i], nil
	}
	if i > 0 {
		return i, data[:i], nil
	}
	return len(data) - len(bytes.TrimLeft(data, "\x00")), nil, nil
}

// maxLast bounds the events demo events keeps in memory: about a day of
// demo traffic, each kept as its eleven printed fields (well under 1 KiB).
const maxLast = 10000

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

	// Without -request only the last N matching events are kept, in a ring,
	// so the memory used does not grow with the audit file.
	var matched []event
	next, malformed := 0, 0
	scanner := bufio.NewScanner(file)
	// Audit records are small; the 1 MiB maximum bounds one record and a longer line ends the scan.
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	scanner.Split(auditLines)
	for scanner.Scan() {
		var record event
		if json.Unmarshal(scanner.Bytes(), &record) != nil {
			malformed++
			continue // a malformed record or an incomplete tail
		}
		if !strings.HasPrefix(record.Kind, "request.") || *requestID != "" && record.RequestID != *requestID {
			continue
		}
		if *requestID != "" || len(matched) < *last {
			matched = append(matched, record)
			continue
		}
		matched[next] = record
		next = (next + 1) % *last
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	write := func(w io.Writer, s string) {
		_, writeErr := fmt.Fprintln(w, s)
		err = errors.Join(err, writeErr)
	}
	for i := range matched {
		write(out, matched[(next+i)%len(matched)].line())
	}
	write(diagnostics, "events: searched only the active audit file; retained rotated files were not searched")
	if malformed > 0 {
		write(diagnostics, fmt.Sprintf("events: skipped %d malformed or partial records", malformed))
	}
	if len(matched) == 0 {
		write(diagnostics, "events: no matching records in the active file; this does not establish non-arrival")
	}
	return err
}
