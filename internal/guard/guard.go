// The guard of one API process: its settings folder (trusted keys, blocked
// accounts, security log), and the handler that runs every check in the
// gateway's order before the API's own handler is reached.

package guard

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

// Files of the settings folder every API of a run shares: the trusted keys
// and the blocked accounts are read; each API appends to its own log.
const (
	KeysFile    = "keys.json"
	BlockedFile = "blocked.json"
	// maxFile bounds each key file read: a key set of a few keys fits with
	// room to spare.
	maxFile = 64 << 10
	// maxBlocked is far above the demo's accounts and bounds the set every
	// request is checked against.
	maxBlocked = 10000
	// maxBlockedBytes fits maxBlocked IDs of policy.MaxSubjectLength bytes,
	// each quoted and followed by a comma, inside the brackets.
	maxBlockedBytes = maxBlocked*(policy.MaxSubjectLength+3) + 2
	// maxInFlight is the gateway's default data.max_in_flight: past it a
	// request is refused 503 before its token is checked, so excess load
	// costs as little as possible.
	maxInFlight = 1024
)

// LogFile is the security log of api in the settings folder.
// One file per API keeps records apart; the log rotates at maxLogBytes.
func LogFile(api string) string { return api + logMarker + ".log" }

// logMarker ends the API name in every security log file name, rotated ones included.
const logMarker = "-security"

// Config is what one API's guard enforces: its own operation table and the
// roles that exist (others in a token are ignored and recorded).
type Config struct {
	Dir, API   string
	Operations []Operation
	Roles      []string
	// Storage is the security log's archive; zero values take the
	// defaults (withDefaults).
	Storage Storage
	// TrustedProxy is the literal IP address of the proxy whose
	// X-Forwarded-For header is trusted; empty trusts no peer.
	TrustedProxy string
}

// Guard holds one API's keys, table, counters, blocked list and log.
type Guard struct {
	api          string
	trustedProxy netip.Addr
	keys         map[string]*rsa.PublicKey
	table        *table
	roles        []string
	limiter      *limiter
	blocked      atomic.Pointer[map[string]bool]
	// blockedFile is the settings folder's list, which Blocked replaces.
	blockedFile settingsFile
	log         *securityLog
	ids         identifiers
	// refusals counts the refusals no control decides; summarise writes them
	// once a minute, and the log's shutdown the rest.
	refusals summary
	inFlight atomic.Int64
	// overloads and capacity count refusals past maxInFlight and past a
	// full rate table, for the control listener.
	overloads, capacity atomic.Uint64
}

// New reads the settings folder and opens the API's security log. Every
// file must be valid: a guard never starts with fewer controls. A log whose folder
// or disk fails is opened later, and the guard refuses its requests until then. The
// log's archiver runs until ctx ends or Close.
func New(ctx context.Context, cfg Config) (*Guard, error) {
	t, err := newTable(cfg.Operations)
	if err != nil {
		return nil, err
	}
	var trustedProxy netip.Addr
	if cfg.TrustedProxy != "" {
		addr, err := netip.ParseAddr(cfg.TrustedProxy)
		if err != nil || addr.Zone() != "" {
			return nil, fmt.Errorf("trusted proxy %q: literal IP address required", cfg.TrustedProxy)
		}
		trustedProxy = addr.Unmap()
	}
	g := &Guard{api: cfg.API, trustedProxy: trustedProxy, table: t, roles: slices.Clone(cfg.Roles), limiter: newLimiter(), blockedFile: settingsFile{path: filepath.Join(cfg.Dir, BlockedFile)}}
	g.ids.prefix = newIdentifiers().prefix
	if g.keys, err = readKeys(filepath.Join(cfg.Dir, KeysFile)); err != nil {
		return nil, err
	}
	if err := g.loadBlocked(g.blockedFile.path); err != nil {
		return nil, fmt.Errorf("%s: %w", BlockedFile, err)
	}
	if g.log, err = openStored(ctx, filepath.Join(cfg.Dir, LogFile(cfg.API)), cfg.Storage.withDefaults(cfg.Dir)); err != nil {
		return nil, err
	}
	g.start()
	return g, nil
}

// Close stops the guard: a new request is refused, those inside end and their
// records are saved, then the log closes and its lock is released. It waits at most
// CloseWait from the first call. After that it returns what is outstanding, and
// the shutdown goes on. A later call returns the state of the same shutdown: nil
// only when it ended completely and in time.
func (g *Guard) Close() error {
	g.log.close()
	return g.log.result()
}

// Refused is closed when an attempt after New found a security log that no later
// attempt can open. The guard then refuses every request, and LogError has the cause.
func (g *Guard) Refused() <-chan struct{} { return g.log.opening.refused }

// LogError is why the security log is not open, nil once it is.
func (g *Guard) LogError() error { return g.log.openError() }

// Idle is closed when Close was called and every guarded request has ended.
func (g *Guard) Idle() <-chan struct{} { return g.log.producers.idle }

// InternalPrefix is the path prefix of the calls between services.
const InternalPrefix = "/internal/"

// Wrap returns next behind every check. /internal/ calls between services
// pass straight through: the caller's key is their control, as in every mode.
// Identity headers are discarded on every path first: only the guard sets
// them, and an internal call carries none.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.Header {
			if strings.HasPrefix(name, policy.GatewayPrefix) {
				r.Header.Del(name)
			}
		}
		if strings.HasPrefix(r.URL.Path, InternalPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		if !g.log.producers.enter() {
			answer(w, http.StatusServiceUnavailable, codeUnavailable)
			return
		}
		defer g.log.producers.leave()
		g.serve(w, r, next)
	})
}

// check is one request on its way through the stages.
type check struct {
	w       http.ResponseWriter
	log     *securityLog
	started time.Time
	client  netip.Addr // invalid when the peer address did not parse
	record  record
	// admitted: the log can hold an admission of this request, so it is owed the refusal.
	admitted bool
}

func (c *check) refuse(at stage, status int, reply code, reason string) {
	c.record.Kind, c.record.Stage, c.record.Decision = kindRejected, at, decisionReject
	c.record.Status, c.record.Error, c.record.Reason = status, reply.name, reason
	c.record.DurationMS = float64(time.Since(c.started)) / float64(time.Millisecond)
	c.log.hand(&c.record, c.admitted)
	answer(c.w, status, reply)
}

// summarised answers a refusal no control decides and counts it in the
// minute's summary instead of a record of its own.
func (g *Guard) summarised(c *check, status int, reply code, reason string) {
	g.refusals.count(reason, c.record.Client)
	answer(c.w, status, reply)
}

func (g *Guard) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	c := &check{w: w, log: g.log, started: time.Now(), record: record{RequestID: g.ids.issue(), API: g.api, Method: r.Method, Path: r.URL.Path}}
	if peer, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		c.client = clientOf(peer.Addr().Unmap(), r.Header, g.trustedProxy)
		c.record.Client = c.client.String()
	}
	w.Header().Set("X-Request-Id", c.record.RequestID)
	// The request ID is the guard's: a client's copy is discarded (Wrap
	// already discarded the identity headers).
	r.Header.Del("X-Request-Id")
	credentials := r.Header.Values("Authorization")
	// RFC 9110 section 7.8, a server ignores Upgrade in an HTTP/1.0 request, as the gateway does.
	if !r.ProtoAtLeast(1, 1) {
		r.Header.Del("Upgrade")
	}
	// A proxy and the API must read the same target: origin- or absolute-form, no CONNECT or Upgrade.
	origin := strings.HasPrefix(r.RequestURI, "/")
	if (!origin && !absoluteForm(r)) || r.Method == http.MethodConnect || r.Header.Get("Upgrade") != "" {
		g.summarised(c, http.StatusBadRequest, codeBadRequest, "ingress")
		return
	}
	if !origin {
		r.Host = r.URL.Host
	}
	// Read any body within the global ceiling before taking an in-flight
	// slot, so a slow upload holds only its own connection.
	body, refused := bufferBody(r)
	if refused != nil {
		g.summarised(c, refused.status, refused.code, refused.reason)
		return
	}
	if !take(&g.inFlight, maxInFlight) {
		g.overloads.Add(1)
		g.summarised(c, http.StatusServiceUnavailable, codeOverloaded, "overloaded")
		return
	}
	defer g.inFlight.Add(-1)
	if _, ok := policy.CanonicalPath(r); !ok {
		g.summarised(c, http.StatusBadRequest, codeBadRequest, "path_not_canonical")
		return
	}
	rule, allow, status := g.table.match(r.URL.Path, r.Method)
	if rule == nil {
		reply := codeNotFound
		if status == http.StatusMethodNotAllowed {
			w.Header().Set("Allow", allow)
			reply = codeMethod
		}
		g.summarised(c, status, reply, reply.name)
		return
	}
	c.record.Operation = rule.ID
	if !rule.Public() && !g.authorise(c, credentials, rule) {
		return
	}
	if !g.limit(c, rule) {
		return
	}
	if refused := readBody(r, body, rule); refused != nil {
		c.refuse(refused.stage, refused.status, refused.code, refused.reason)
		return
	}
	c.record.Kind, c.record.Stage, c.record.Decision = kindAdmitted, stageLog, decisionAdmit
	// The request waits for its record to be synced, so it never runs
	// unlogged. A timed-out admission was withdrawn, or is written and
	// superseded by this refusal of the same request.
	if err := c.log.commit(r.Context(), &c.record); err != nil {
		c.admitted = errors.Is(err, errLogTaken) || errors.Is(err, errLogSaved)
		reason := "log_unavailable"
		if errors.Is(err, errLogTimeout) {
			reason = "log_timeout"
		}
		c.refuse(stageLog, http.StatusServiceUnavailable, codeUnavailable, reason)
		return
	}
	r.Header.Set("X-Request-Id", c.record.RequestID)
	if !rule.Public() {
		r.Header.Set(policy.SubjectHeader, c.record.Subject)
		r.Header.Set(policy.RolesHeader, strings.Join(c.record.Roles, ","))
	}
	recorder := &statusRecorder{ResponseWriter: w}
	// A handler that panics still gets its outcome: decision failed, 500
	// unless a status was already sent. The panic goes on to net/http.
	handled := false
	defer func() {
		if !handled {
			status := http.StatusInternalServerError
			if recorder.wrote {
				status = recorder.code()
			}
			c.outcome(decisionFailed, status)
		}
	}()
	next.ServeHTTP(recorder, r)
	handled = true
	c.outcome(decisionHandled, recorder.code())
}
