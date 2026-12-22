// Demo commands for a running stack: a demo account token from Fetch
// Accounts, a reset of every service's seed, and the gateway's request events.

package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	document "github.com/Alex-Zechariah-02/apiward/policy"
	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

const (
	maxControlBody = 1 << 20
)

// token obtains a demo account token from Fetch Accounts. It never reads a
// private key or changes token claims or lifetime.
func token(args []string) error {
	set := flag.NewFlagSet("token", flag.ContinueOnError)
	subject := set.String("subject", "", "seeded demo account ID")
	// Only the default is accepted: Accounts' lifetime is fixed, and the flag lets a script state it.
	ttl := set.Duration("ttl", maxTokenTTL, "fixed Accounts token lifetime")
	dir, err := parse(set, args)
	if err != nil {
		return err
	}
	if err = checkDemo(dir); err != nil {
		return err
	}
	if !document.IsSubjectID(*subject) || *ttl != maxTokenTTL {
		return fmt.Errorf("use a seeded subject and the fixed %v lifetime", maxTokenTTL)
	}
	compact, expires, err := accountToken(*subject)
	if err != nil {
		return err
	}
	fmt.Println(compact)
	fmt.Fprintf(os.Stderr, "token for %s, expires %s\n", *subject, expires.UTC().Format(time.RFC3339))
	return nil
}

func accountToken(subject string) (string, time.Time, error) {
	for _, user := range services.Users() {
		if user.ID == subject {
			accounts, err := serviceListen("accounts")
			if err != nil {
				return "", time.Time{}, err
			}
			return accountLogin("http://"+accounts, user.Email)
		}
	}
	return "", time.Time{}, errors.New("unknown demo account")
}

// reset restores each service's seed through its isolated protected control.
func reset(args []string) error {
	dir, err := parse(flag.NewFlagSet("reset", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err = checkDemo(dir); err != nil {
		return err
	}
	secret, err := os.ReadFile(filepath.Join(dir, secretFile))
	if err != nil {
		return err
	}
	// A wedged control listener must not hang the reset: 10s ends the request, its outcome unknown.
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: refuseRedirect}
	defer client.CloseIdleConnections()
	return resetAll(client, resetOrder(fetchServices), strings.TrimSpace(string(secret)))
}

// resetOrder lists the services that call another first, then the rest, each
// group in list order: Orders' reset releases its stock reservations at
// Inventory, so Inventory's own reset comes after and clears those calls.
func resetOrder(list []demoService) []demoService {
	callers := services.Callers()
	var first, rest []demoService
	for _, service := range list {
		if slices.Contains(callers, service.name) {
			first = append(first, service)
		} else {
			rest = append(rest, service)
		}
	}
	return append(first, rest...)
}

// resetError keeps the joined reset text while carrying each failed service.
type resetError struct {
	services []string
	errs     []error
}

func (e *resetError) Error() string {
	lines := make([]string, len(e.services))
	for i := range e.services {
		lines[i] = fmt.Sprintf("resetting %s: %v", e.services[i], e.errs[i])
	}
	return strings.Join(lines, "\n")
}

func (e *resetError) Unwrap() []error {
	return e.errs
}

// resetAll resets every one of services, trying each even after a failure,
// and names every service that failed.
func resetAll(client *http.Client, services []demoService, secret string) error {
	var failure resetError
	for _, service := range services {
		digest, err := resetService(client, service, secret)
		if err != nil {
			failure.services = append(failure.services, service.name)
			failure.errs = append(failure.errs, err)
			continue
		}
		fmt.Printf("%-9s %s seed restored\n", service.name, digest)
	}
	if len(failure.services) == 0 {
		return nil
	}
	return &failure
}

// resetService restores one service's seed and returns the seed's digest.
func resetService(client *http.Client, service demoService, secret string) (string, error) {
	request, err := http.NewRequest(http.MethodPost, "http://"+service.control+services.ResetPath, http.NoBody)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("no answer; its reset outcome is unknown: %w", err)
	}
	var state services.State
	// A reset answer is a small state object, so maxControlBody bounds the read from a broken listener.
	dec := json.NewDecoder(io.LimitReader(response.Body, maxControlBody))
	dec.DisallowUnknownFields()
	decodeErr := dec.Decode(&state)
	closeErr := response.Body.Close()
	hash, hashErr := hex.DecodeString(state.SHA256)
	if response.StatusCode != http.StatusOK || decodeErr != nil || state.Service != service.name || hashErr != nil || len(hash) != sha256.Size {
		return "", errors.Join(fmt.Errorf("invalid reset answer, status %d", response.StatusCode), closeErr)
	}
	return state.SHA256, closeErr
}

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
