// The demo tool's Admin API client: the Dashboard's protocol (Origin, session
// cookie, CSRF token) for enrolment, sign-in and staging.

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// classified keeps an error's exact text while exposing its kind to errors.Is.
type classified struct{ kind, err error }

func (c classified) Error() string { return c.err.Error() }

func (c classified) Unwrap() []error { return []error{c.kind, c.err} }

func classify(kind, err error) error { return classified{kind: kind, err: err} }

// adminClient speaks the Admin API's protocol as the Dashboard does: the
// admin Origin on every request and, once signed in, the session cookie and
// the session's CSRF token on every change.
type adminClient struct {
	origin string // the admin listener's origin: request URLs and the Origin header
	client *http.Client
	cookie string
	csrf   string
}

// The gateway's administrator session cookie, the route that opens and ends a
// session, and the route that reads the policy in force.
const (
	adminSessionCookie = "__Host-gateway-admin"
	sessionPath        = "/admin/session"
	policyPath         = "/admin/policy"
)

func newAdminClient() *adminClient {
	return adminAt(resolved.admin)
}

func adminAt(address string) *adminClient {
	// 30 s: an Admin API call that never answers fails instead of blocking setup forever.
	return &adminClient{origin: "http://" + address, client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, CheckRedirect: refuseRedirect}}
}

// statusError is an Admin API answer with another status than the wanted one.
type statusError struct {
	request string
	status  int
	body    []byte
}

func (r *statusError) Error() string {
	return fmt.Sprintf("%s: %d %s", r.request, r.status, strings.TrimSpace(string(r.body)))
}

// send makes one request and requires the wanted status. It never resends: a
// request without an answer may still have been applied.
func (a *adminClient) send(method, path string, body []byte, headers map[string]string, wanted int) (head http.Header, reply []byte, err error) {
	// #nosec G704 -- requests go only to the local gateway Admin API address
	request, err := http.NewRequest(method, a.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	request.Header.Set("Origin", a.origin)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if a.cookie != "" {
		request.Header.Set("Cookie", a.cookie)
	}
	if a.csrf != "" && method != http.MethodGet {
		request.Header.Set("X-CSRF-Token", a.csrf)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	// #nosec G704 -- requests go only to the local gateway Admin API address
	response, err := a.client.Do(request)
	if err != nil {
		return nil, nil, fmt.Errorf("%s %s: no answer from the gateway, so it may or may not have been applied; check the Dashboard: %w", method, path, err)
	}
	defer func() {
		err = errors.Join(err, response.Body.Close())
	}()
	const maxAdminBody = 1 << 20
	reply, err = io.ReadAll(io.LimitReader(response.Body, maxAdminBody))
	if err != nil {
		return nil, nil, err
	}
	if response.StatusCode != wanted {
		return nil, nil, &statusError{request: method + " " + path, status: response.StatusCode, body: reply}
	}
	return response.Header, reply, nil
}

func marshal(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func mutationHeaders(ifMatch string) map[string]string {
	headers := map[string]string{"Idempotency-Key": newKey()}
	if ifMatch != "" {
		headers["If-Match"] = ifMatch
	}
	return headers
}

func newKey() string {
	// 16 random bytes (128 bits) in hex: every mutation gets its own idempotency key.
	key := make([]byte, 16)
	rand.Read(key)
	return hex.EncodeToString(key)
}

// healthBody bounds the small state object a health answer carries.
const healthBody = 1024

func (a *adminClient) read(request *http.Request, limit int64) (status int, body []byte, err error) {
	response, err := a.client.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: no answer from the gateway: %w", request.Method, request.URL.Path, err)
	}
	defer func() {
		err = errors.Join(err, response.Body.Close())
	}()
	body, err = io.ReadAll(io.LimitReader(response.Body, limit))
	if err != nil {
		return 0, nil, err
	}
	return response.StatusCode, body, nil
}

// health reads the health answer, which is 200 in a deployment mode and
// 503 when no authority is usable.
func (a *adminClient) health(ctx context.Context) (state string, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, a.origin+"/admin/health", nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("Origin", a.origin)
	status, body, err := a.read(request, healthBody)
	if err != nil {
		return "", err
	}
	if status != http.StatusOK && status != http.StatusServiceUnavailable {
		return "", fmt.Errorf("GET /admin/health: status %d", status)
	}
	var health struct {
		State string `json:"state"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&health); err != nil {
		return "", err
	}
	if health.State == "" {
		return "", errors.New("GET /admin/health: the answer holds no state")
	}
	return health.State, nil
}

func (a *adminClient) signIn(password string) error {
	header, reply, err := a.send(http.MethodPost, sessionPath, marshal(map[string]string{"name": upAdmin, "password": password}), nil, http.StatusCreated)
	if err != nil {
		return fmt.Errorf("signing in as %s: %w", upAdmin, err)
	}
	// The client keeps a session only once the whole answer holds one.
	found := ""
	for _, value := range header.Values("Set-Cookie") {
		cookie, err := http.ParseSetCookie(value)
		if err != nil {
			return fmt.Errorf("the session answer held a malformed cookie: %w", err)
		}
		if cookie.Name == adminSessionCookie {
			found = cookie.Name + "=" + cookie.Value
		}
	}
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	if err := json.Unmarshal(reply, &session); err != nil || found == "" || session.CSRF == "" {
		return errors.New("the sign-in answer held no session")
	}
	a.cookie, a.csrf = found, session.CSRF
	return nil
}

// signOut ends the session and forgets it either way; a failure is reported to
// out, as the command's own result already stands and the session still ends at
// the idle timeout.
func (a *adminClient) signOut(out io.Writer) {
	if _, _, err := a.send(http.MethodDelete, sessionPath, nil, nil, http.StatusNoContent); err != nil {
		fmt.Fprintf(out, "sign-out failed; the session ends at the gateway's idle timeout: %v\n", err)
	}
	a.cookie, a.csrf = "", ""
}

type stagedCandidate struct {
	ID       int64  `json:"id"`
	Checksum string `json:"checksum"`
}

// stage stores a complete policy document as a candidate prepared against
// the confirmed revision named by ifMatch.
func (a *adminClient) stage(document []byte, ifMatch string) (stagedCandidate, error) {
	body := append(append([]byte(`{"policy":`), document...), '}')
	_, reply, err := a.send(http.MethodPost, "/admin/candidates", body, mutationHeaders(ifMatch), http.StatusCreated)
	if err != nil {
		return stagedCandidate{}, err
	}
	var staged struct {
		Candidate stagedCandidate `json:"candidate"`
	}
	err = json.Unmarshal(reply, &staged)
	return staged.Candidate, err
}

// maxPolicyFile bounds the read of a policy file. The gateway decides the
// policy's size by its own limits.policy_bytes and names both sizes when it
// refuses one; 4 MiB is far above any limit it accepts.
const maxPolicyFile = 4 << 20

var errPolicySize = errors.New("policy file above the read bound")

// genesisRevision is the ETag APIWard's Admin API gives a deployment before
// its first policy ("r" and confirmed revision 0); staging the first
// candidate against any other value is refused there, and the round-trip
// test stages against it.
const genesisRevision = `"r0"`

// compactFile reads the policy file at path, at most maxPolicyFile bytes, and
// returns it compacted.
func compactFile(path string) (data []byte, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	data, err = io.ReadAll(io.LimitReader(file, maxPolicyFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPolicyFile {
		return nil, classify(errPolicySize, fmt.Errorf("%s is larger than %d bytes", path, maxPolicyFile))
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return compact.Bytes(), nil
}
