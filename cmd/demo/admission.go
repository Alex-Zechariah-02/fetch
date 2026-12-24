// The gateway's process log as demo run reads it: the protected admission
// status the gateway reports at start, then every later change of it. Each
// read continues where the last one ended, and an over-long line is skipped.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Bounds of one read of gateway.log: 4 MiB of new output at most, and a line
// that reaches 1 MiB without ending is not a gateway record, so it is skipped.
const (
	logChunk = 4 << 20
	logLine  = 1 << 20
)

// gatewayLog reads the gateway's log from offset on, one complete line at a time.
type gatewayLog struct {
	path     string
	offset   int64
	skipping bool // inside an over-long line, until its end
}

// logEvent is the part of a gateway log record that demo run reads.
type logEvent struct {
	Message   string `json:"msg"`
	Admission string `json:"admission"`
	Reason    string `json:"reason"`
	Error     string `json:"error"`
}

// next returns the complete records written since the last call. A partial
// last line is left for the next call.
func (g *gatewayLog) next() (events []logEvent, err error) {
	file, err := os.Open(g.path)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	if _, err := file.Seek(g.offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, logChunk))
	if err != nil {
		return nil, err
	}
	for {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			break
		}
		line := data[:end]
		g.offset += int64(end + 1)
		data = data[end+1:]
		if g.skipping {
			g.skipping = false
			continue
		}
		if len(line) >= logLine {
			continue
		}
		var event logEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		if event.Message != "" {
			events = append(events, event)
		}
	}
	if len(data) >= logLine {
		g.offset += int64(len(data))
		g.skipping = true
	}
	return events, nil
}

// admission is the status of the start record among events and the events
// after it, or "" and nil.
func admission(events []logEvent) (string, []logEvent) {
	for index, event := range events {
		if event.Message == "protected admission" {
			return event.Admission, events[index+1:]
		}
	}
	return "", nil
}

// awaitAdmission waits until log holds the gateway's admission status and
// returns it with the events after it. It fails when a child exits first or
// the deadline passes; a cancelled ctx returns errCancelled. A gateway in
// recovery runs on a restored database, so the marker that a launch left for
// the earlier database is removed.
func (c *children) awaitAdmission(ctx context.Context, log *gatewayLog, deadline time.Time) (string, []logEvent, error) {
	for {
		events, err := log.next()
		if err != nil {
			return "", nil, err
		}
		status, rest := admission(events)
		if status == recoveryState {
			return status, rest, unmarkConfirmed(c.dir)
		}
		if status != "" {
			return status, rest, nil
		}
		select {
		case result := <-c.exited:
			if c.stopping(ctx, result) {
				return "", nil, errCancelled
			}
			return "", nil, fmt.Errorf("%s exited before admission status (%w); see its log in %s", result.name, result.cause(), c.dir)
		case <-ctx.Done():
			return "", nil, errCancelled
		// Reads the new part of the gateway's log every 50 ms, often enough to notice admission without spinning.
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return "", nil, fmt.Errorf("gateway did not report native admission status; see %s", log.path)
		}
	}
}

// admissionChanges are the lines that tell the operator protected admission
// stopped or resumed after the start, from records such as "protected
// admission unavailable" or "audit log failed; protected admission disabled".
func admissionChanges(events []logEvent) []string {
	var lines []string
	for _, event := range events {
		if event.Message == "protected admission" || !strings.Contains(event.Message, "protected admission") {
			continue
		}
		line := "gateway: " + event.Message
		if detail := strings.TrimSpace(event.Reason + " " + event.Error); detail != "" {
			line += fmt.Sprintf(" (%s)", detail)
		}
		lines = append(lines, line)
	}
	return lines
}
