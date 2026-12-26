// The model of built-in protection's decision that the random sequences of
// machine_decision_test.go check a guard against: one table of operations, and
// the order of the checks that docs/modes.md gives.

package guard

import (
	"net/netip"
	"slices"
	"strings"
	"time"
)

// call is one request as its client sends it.
type call struct {
	Method, Path   string
	Peer, Visitor  string // the peer's address and the address that it forwards for
	Upgrade        bool
	Scheme         string // of the Authorization field; "" sends none
	Twice          bool   // the Authorization field is repeated
	Token          ticket
	Body           string // "" declares no body
	Media, Encoded string
	Abandoned      bool // the client is gone before the answer
}

// ticket is one token: who signed it under which key ID, and its claims.
type ticket struct {
	Kid              string
	Signer           int
	Issuer, Audience string
	Subject          string
	Roles            string // with a comma between two
	Expires, Starts  int64  // seconds after the start of the test's clock
	Extra            bool   // a header member that the profile does not know
}

// decided is the answer that the documents give.
type decided struct {
	status        int
	code          string
	stage         stage
	reason        string // "" for a refusal whose reason the documents leave open
	counted       bool   // in the minute's summary, with no record of its own
	operation     string
	subject       string
	roles, others []string // the defined and the undefined roles
}

// decisionModel is the state that a decision depends on.
type decisionModel struct {
	epoch   time.Time
	keys    map[string]int // the signer that each trusted key ID names
	blocked []string
	served  map[string][]int64 // admitted request times in ms, by operation and client
}

const (
	ruleWindow  = 10 * time.Second
	noteCeiling = 40
	noteSchema  = `{"n":1}`
	proxyPeer   = "127.0.0.3"
)

// modelRoles are the roles that exist.
func modelRoles() []string { return []string{"admin", "customer"} }

func modelOperations() []Operation {
	return []Operation{
		{ID: "catalogue", API: "orders", Method: "GET", Target: "/orders/open", Count: 2, Window: ruleWindow},
		{ID: "list", API: "orders", Method: "GET", Target: "/orders", Roles: []string{"admin", "customer"}, Count: 3, Window: ruleWindow},
		{ID: "note", API: "orders", Method: "POST", Target: "/orders", Roles: []string{"customer"}, Count: 2, Window: ruleWindow, MaxBytes: noteCeiling,
			Schema: map[string]any{"type": "object", "required": []any{"n"}, "properties": map[string]any{"n": map[string]any{"type": "integer"}}, "additionalProperties": false}},
		{ID: "remove", API: "orders", Method: "DELETE", Target: "/orders/*", Roles: []string{"admin"}, Count: 2, Window: ruleWindow},
	}
}

func refusedAt(at stage, status int, code, reason string) decided {
	return decided{status: status, code: code, stage: at, reason: reason}
}

func countedAs(status int, code, reason string) decided {
	return decided{status: status, code: code, reason: reason, counted: true}
}

// route finds the operation of a call: the exact path first, then the path
// below a prefix. allow lists the methods of a path that lacks this one.
func route(c call) (op Operation, allow string, found bool) {
	var methods []string
	for _, exact := range []bool{true, false} {
		for _, op := range modelOperations() {
			prefix, below := strings.CutSuffix(op.Target, "*")
			matches := c.Path == op.Target
			if !exact {
				matches = below && strings.HasPrefix(c.Path, prefix) && len(c.Path) > len(prefix)
			}
			if !matches {
				continue
			}
			if op.Method == c.Method {
				return op, "", true
			}
			methods = append(methods, op.Method)
		}
		if len(methods) > 0 {
			break
		}
	}
	return Operation{}, strings.Join(methods, ", "), false
}

// decide answers c at now, and counts it when its rate rule admits it.
func (m *decisionModel) decide(c call, now time.Time) decided {
	switch {
	case c.Upgrade:
		return countedAs(400, "bad_request", "ingress")
	case len(c.Body) > 16384:
		return countedAs(413, "payload_too_large", "too_large")
	case strings.Contains(c.Path, "/./"):
		return countedAs(400, "bad_request", "path_not_canonical")
	}
	op, allow, found := route(c)
	switch {
	case !found && allow == "":
		return countedAs(404, "not_found", "not_found")
	case !found:
		return countedAs(405, "method_not_allowed", "method_not_allowed")
	}
	d := decided{}
	who := clientKey(c)
	if len(op.Roles) > 0 {
		if reason := m.tokenFault(c, now); reason != "" {
			d = refusedAt(stageJWT, 401, "unauthenticated", reason)
			d.operation = op.ID
			return d
		}
		d = m.authorised(c.Token, op)
		who = c.Token.Subject
	}
	if d.status == 0 {
		d.answerTo(m.limited(op, who, now))
	}
	if d.status == 0 {
		d.answerTo(bodyFault(c, op))
	}
	d.operation = op.ID
	if d.status == 0 {
		d.status, d.stage = 200, stageLog
	}
	return d
}

// answerTo takes the refusal r and keeps who asked.
func (d *decided) answerTo(r decided) {
	d.status, d.code, d.stage, d.reason = r.status, r.code, r.stage, r.reason
}

// tokenFault is the reason that refuses the credential of c, or "".
func (m *decisionModel) tokenFault(c call, now time.Time) string {
	k := c.Token
	signer, trusted := m.keys[k.Kid]
	at := func(seconds int64) time.Time { return m.epoch.Add(time.Duration(seconds) * time.Second) }
	switch {
	case c.Scheme == "":
		return "missing_credential"
	case c.Twice || !strings.EqualFold(c.Scheme, "Bearer"):
		return "malformed_credential"
	case k.Extra:
		return "unsupported_header"
	case !trusted:
		return "unknown_kid"
	case signer != k.Signer:
		return "invalid_signature"
	case k.Issuer != "fetch-accounts":
		return "wrong_issuer"
	case k.Audience != "fetch-gateway":
		return "wrong_audience"
	case !now.Before(at(k.Expires + 60)):
		return "expired"
	case now.Before(at(k.Starts - 60)):
		return "not_yet_valid"
	}
	return ""
}

// authorised checks the blocked list, then the roles that exist.
func (m *decisionModel) authorised(k ticket, op Operation) decided {
	d := decided{}
	permitted := false
	for role := range strings.SplitSeq(k.Roles, ",") {
		switch {
		case role == "":
		case !slices.Contains(modelRoles(), role):
			d.others = append(d.others, role)
		default:
			d.roles = append(d.roles, role)
			permitted = permitted || slices.Contains(op.Roles, role)
		}
	}
	d.subject = k.Subject
	switch {
	case slices.Contains(m.blocked, k.Subject):
		d.answerTo(refusedAt(stageRBAC, 403, "account_blocked", "account_blocked"))
	case !permitted:
		d.answerTo(refusedAt(stageRBAC, 403, "forbidden", "no_permit"))
	}
	return d
}

// clientKey is what a public operation counts: the visitor that the trusted
// proxy names, or the peer; an IPv6 client by its /64.
func clientKey(c call) string {
	address := c.Peer
	if c.Peer == proxyPeer && c.Visitor != "" {
		address = c.Visitor
	}
	ip := netip.MustParseAddr(address)
	if ip.Is4() {
		return address
	}
	prefix, err := ip.Prefix(64)
	if err != nil {
		return err.Error()
	}
	return prefix.String()
}

// limited applies the weighted sliding window to every admitted time: with C
// in this window, P in the one before and d since this one began, a request
// passes when C + P*(W-d)/W + 1 is at most the count.
func (m *decisionModel) limited(op Operation, who string, now time.Time) decided {
	key := op.ID + " " + who
	if !m.passes(op, key, now) {
		return refusedAt(stageRate, 429, "rate_limited", "quota_exceeded")
	}
	m.served[key] = append(m.served[key], now.UnixMilli())
	return decided{}
}

func (m *decisionModel) passes(op Operation, key string, now time.Time) bool {
	window, at := op.Window.Milliseconds(), now.UnixMilli()
	start := at / window * window
	var current, previous int64
	for _, t := range m.served[key] {
		switch {
		case t >= start:
			current++
		case t >= start-window:
			previous++
		}
	}
	return current*window+previous*(window-(at-start))+window <= int64(op.Count)*window
}

// bodyFault checks the body in the documented order: size, media type,
// content encoding, document, schema.
func bodyFault(c call, op Operation) decided {
	switch {
	case op.Schema == nil && c.Body != "":
		return refusedAt(stageBody, 400, "bad_request", "unexpected_body")
	case op.Schema == nil:
		return decided{}
	case len(c.Body) > op.MaxBytes:
		return refusedAt(stageBody, 413, "payload_too_large", "too_large")
	case c.Media != "application/json":
		return refusedAt(stageBody, 415, "unsupported_media_type", "media_type")
	case c.Encoded != "" && c.Encoded != "identity":
		return refusedAt(stageBody, 415, "unsupported_media_type", "content_encoding")
	case c.Body == `{"n":1,"n":2}`:
		return refusedAt(stageBody, 400, "bad_request", "duplicate_member")
	case c.Body == "" || c.Body == `{"n":`:
		return refusedAt(stageBody, 400, "bad_request", "")
	case c.Body != noteSchema:
		return refusedAt(stageValidation, 400, "bad_request", "schema_mismatch")
	}
	return decided{}
}
