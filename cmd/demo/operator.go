// Operator commands of the demo tool: Fetch sign-ins, bounded attack traffic,
// policy export and staging.

package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

const (
	loginLimit = 64 << 10
	drainLimit = 1 << 20
	maxFlood   = 10_000
)

var errUnreadableReply = errors.New("Accounts answered the sign-in with no readable reply")
var errIncompleteReply = errors.New("Accounts answered the sign-in without a token or expires_at")
var errScenarioChoice = errors.New("choose flood-search, flood-login or flood-orders")
var errFloodCount = fmt.Errorf("use a count from 1 to %d", maxFlood)
var errLoopbackSource = errors.New("use an IPv4 loopback source")
var errPolicyChoice = errors.New("choose policy export or policy stage")
var errPolicyFile = errors.New("an output or input file is required")

func accountLogin(origin, email string) (string, time.Time, error) {
	// Five seconds: an Accounts that does not answer fails the sign-in instead of hanging.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, CheckRedirect: refuseRedirect}
	defer client.CloseIdleConnections()
	return loginWithClient(client, origin, email, "")
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// loginWithClient signs email in at the Accounts at origin; visitor, when
// not empty, is the client address X-Forwarded-For names.
func loginWithClient(client *http.Client, origin, email, visitor string) (token string, expires time.Time, err error) {
	request, err := http.NewRequest(http.MethodPost, origin+"/accounts/login", bytes.NewReader(marshal(map[string]string{"email": email, "password": "FetchDemo2026!"})))
	if err != nil {
		return "", time.Time{}, err
	}
	request.GetBody = nil
	request.Header.Set("Content-Type", "application/json")
	if visitor != "" {
		request.Header.Set("X-Forwarded-For", visitor)
	}
	response, err := client.Do(request)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("Accounts did not answer: %w", err)
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	var reply struct {
		Token   string        `json:"token"`
		Expires time.Time     `json:"expires_at"`
		User    services.User `json:"user"`
	}
	if response.StatusCode != http.StatusOK {
		return "", time.Time{}, fmt.Errorf("Accounts refused the sign-in (status %d)", response.StatusCode)
	}
	// At most 64 KiB of a sign-in reply is decoded; a cut-off answer or an unknown member fails the sign-in.
	decoder := json.NewDecoder(io.LimitReader(response.Body, loginLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&reply); err != nil {
		return "", time.Time{}, fmt.Errorf("%w: %w", errUnreadableReply, err)
	}
	if reply.Token == "" || reply.Expires.IsZero() {
		return "", time.Time{}, errIncompleteReply
	}
	return reply.Token, reply.Expires, nil
}

// attack sends one scenario's requests to the demonstration's gateway from
// another loopback source address, or with -target to a gateway on another
// host from this machine's own address, and prints the answers by status.
func attack(args []string) error {
	return runAttack(args, "http://"+dataListen)
}

func runAttack(args []string, defaultOrigin string) error {
	set := flag.NewFlagSet("attack", flag.ContinueOnError)
	scenario := set.String("scenario", "", "flood-search, flood-login or flood-orders")
	from := set.String("from", "127.0.0.50", "source IPv4 loopback address, on the demonstration's machine")
	dir := set.String("dir", "", "demonstration directory, on the demonstration's machine")
	target := set.String("target", "", "a gateway on another host: its shop origin, such as https://203.0.113.10:9480")
	ca := set.String("ca", "", "with -target: CA certificate (PEM) the gateway's certificate is checked against (default: the system's)")
	count := set.Int("count", 100, fmt.Sprintf("number of requests (1 to %d)", maxFlood))
	if err := set.Parse(args); err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("attack takes no arguments\n" + usage)
	}
	if *scenario != "flood-search" && *scenario != "flood-login" && *scenario != "flood-orders" {
		return errScenarioChoice
	}
	if *count < 1 || *count > maxFlood {
		return errFloodCount
	}
	var client *http.Client
	var origin, source string
	var err error
	if *target != "" {
		if err := onlyFlags(set, "scenario", "count", "target", "ca"); err != nil {
			return err
		}
		origin, client, err = remoteClient(*target, *ca)
		source = "target=" + origin
	} else {
		if err := onlyFlags(set, "scenario", "count", "from", "dir"); err != nil {
			return err
		}
		origin, source = defaultOrigin, "from="+*from
		client, err = localClient(*from, *dir)
	}
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	token := ""
	if *scenario == "flood-orders" {
		// This limit is per account: a different source address alone would
		// still consume Customer 1's checkout budget.
		token, _, err = loginWithClient(client, origin, "customer2@fetch.test", "")
		if err != nil {
			return err
		}
	}
	// A whole run ends after a minute: the expired context fails the next request.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	counts := map[int]int{}
	start := time.Now()
	for range *count {
		method, path, body := "GET", "/inventory/search?q=rice", []byte(nil)
		switch *scenario {
		case "flood-login":
			method, path, body = "POST", "/accounts/login", marshal(map[string]string{"email": "nobody@fetch.test", "password": "wrong-password"})
		case "flood-orders":
			method, path, body = "POST", "/orders", marshal(map[string]any{"merchant": "MER-001", "items": []map[string]any{{"item": "ITM-001", "quantity": 1}}, "address": map[string]string{"line1": "12 Jalan Telawi 3", "postcode": "59100", "city": "Kuala Lumpur", "state": "Wilayah Persekutuan Kuala Lumpur"}, "payment": "cash"})
		}
		request, err := http.NewRequestWithContext(ctx, method, origin+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		request.GetBody = nil // A write without an answer is never retried by the transport.
		if body != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("Idempotency-Key", newKey())
		}
		response, err := client.Do(request)
		if err != nil {
			fmt.Printf("scenario=%s %s responses=%v elapsed=%s; stopped with an unknown request outcome\n", *scenario, source, counts, time.Since(start).Round(time.Millisecond))
			return err
		}
		// The drain stops at 1 MiB, so a huge answer is not read past that; its status counts.
		_, readErr := io.Copy(io.Discard, io.LimitReader(response.Body, drainLimit))
		if err := errors.Join(readErr, response.Body.Close()); err != nil {
			return err
		}
		counts[response.StatusCode]++
	}
	fmt.Printf("scenario=%s %s requests=%d responses=%v elapsed=%s\n", *scenario, source, *count, counts, time.Since(start).Round(time.Millisecond))
	return nil
}

// localClient sends from the IPv4 loopback address from, on the machine of
// the demonstration in dir.
func localClient(from, dir string) (*http.Client, error) {
	address, err := netip.ParseAddr(from)
	if err != nil || !address.Is4() || !address.IsLoopback() {
		return nil, errLoopbackSource
	}
	if dir == "" {
		return nil, errors.New("-dir is required without -target\n" + usage)
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return nil, err
	}
	if err := checkDemo(dir); err != nil {
		return nil, err
	}
	// Two seconds to connect, five for a request: a stall ends the run instead of hanging it.
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IP(address.AsSlice())}, Timeout: 2 * time.Second}
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, DialContext: dialer.DialContext}, CheckRedirect: refuseRedirect}, nil
}

// remoteClient checks target, a gateway's https origin, and returns it
// without a trailing slash with a client that checks the gateway's
// certificate against the CA file at ca, or the system's roots.
func remoteClient(target, ca string) (string, *http.Client, error) {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") ||
		parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", nil, errors.New("-target is a gateway's https origin, such as https://203.0.113.10:9480")
	}
	// TLS 1.2 at least: the client never accepts an older version from the gateway.
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if ca != "" {
		data, err := os.ReadFile(ca)
		if err != nil {
			return "", nil, err
		}
		config.RootCAs = x509.NewCertPool()
		if !config.RootCAs.AppendCertsFromPEM(data) {
			return "", nil, fmt.Errorf("%s holds no CA certificate", ca)
		}
	}
	// Five seconds a request: a remote gateway that stops answering ends the run.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, TLSClientConfig: config}, CheckRedirect: refuseRedirect}
	return "https://" + parsed.Host, client, nil
}

func operatorSession(dir string) (*adminClient, error) {
	if err := checkDemo(dir); err != nil {
		return nil, err
	}
	password, err := readSecretLine("Password of Dashboard administrator " + upAdmin + " (not shown): ")
	if err != nil {
		return nil, err
	}
	admin := newAdminClient()
	if err = admin.signIn(password); err != nil {
		admin.client.CloseIdleConnections()
		return nil, err
	}
	return admin, nil
}

func policy(args []string) error {
	if len(args) == 0 || args[0] != "export" && args[0] != "stage" {
		return errPolicyChoice
	}
	set := flag.NewFlagSet("policy "+args[0], flag.ContinueOnError)
	var path *string
	if args[0] == "export" {
		path = set.String("out", "", "new output file")
	} else {
		path = set.String("file", "", "complete policy file")
	}
	dir, err := parse(set, args[1:])
	if err != nil {
		return err
	}
	if *path == "" {
		return errPolicyFile
	}
	var document []byte
	if args[0] == "stage" {
		document, err = compactFile(*path)
		if err != nil {
			return err
		}
	}
	admin, err := operatorSession(dir)
	if err != nil {
		return err
	}
	defer admin.signOut(os.Stderr)
	header, body, err := admin.send("GET", policyPath, nil, nil, http.StatusOK)
	if err != nil {
		return err
	}
	if args[0] == "export" {
		var revision struct {
			Document json.RawMessage `json:"document"`
		}
		if json.Unmarshal(body, &revision) != nil || len(revision.Document) == 0 {
			return errors.New("policy response has no document")
		}
		if err := writeNewFile(*path, append(revision.Document, '\n')); err != nil {
			return err
		}
		fmt.Println("confirmed policy exported to", *path)
		return nil
	}
	candidate, err := admin.stage(document, header.Get("ETag"))
	if err != nil {
		return err
	}
	fmt.Printf("candidate %d staged; checksum %s; policy is not activated\n", candidate.ID, candidate.Checksum)
	return nil
}
