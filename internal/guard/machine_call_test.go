// The requests of the decision machine: how one is drawn, signed and sent.

package guard

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// ring holds the test's signing keys and the tokens signed so far: each test
// clock starts at the same time, so a token serves every sequence.
type ring struct {
	keys   []*rsa.PrivateKey
	signed map[ticket]string
}

func (r *ring) token(t *testing.T, epoch time.Time, k ticket) string {
	if token, done := r.signed[k]; done {
		return token
	}
	header := map[string]any{"alg": "RS256", "typ": "JWT", "kid": k.Kid}
	if k.Extra {
		header["jku"] = "https://keys.test/"
	}
	roles := []string{}
	if k.Roles != "" {
		roles = strings.Split(k.Roles, ",")
	}
	members, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := json.Marshal(map[string]any{"iss": k.Issuer, "aud": k.Audience, "sub": k.Subject, "roles": roles,
		"exp": epoch.Unix() + k.Expires, "nbf": epoch.Unix() + k.Starts})
	if err != nil {
		t.Fatal(err)
	}
	r.signed[k] = signRaw(t, r.keys[k.Signer], string(members), string(claims))
	return r.signed[k]
}

func drawCall(t *rapid.T) call {
	pick := func(name string, values ...string) string { return rapid.SampledFrom(values).Draw(t, name) }
	odd := func(name string) bool { return rapid.IntRange(0, 11).Draw(t, name) == 11 }
	// Most calls pass the token, so that the later checks decide too.
	strange := rapid.IntRange(0, 3).Draw(t, "strange credential") == 3
	c := call{Peer: pick("peer", "192.0.2.1", "127.0.0.3", "2001:db8::1", "2001:db8::2", "2001:db8:0:1::1"),
		Visitor: pick("visitor", "", "192.0.2.1", "198.51.100.7"), Upgrade: odd("upgrade"), Abandoned: odd("abandoned")}
	target := pick("target", "GET /orders/open", "GET /orders", "GET /orders", "POST /orders", "POST /orders", "POST /orders", "DELETE /orders/7", "DELETE /orders/open",
		"PUT /orders", "GET /orders/", "GET /missing", "GET /orders/./open")
	c.Method, c.Path, _ = strings.Cut(target, " ")
	c.Scheme = "Bearer"
	c.Token = ticket{Kid: "k1", Issuer: Issuer, Audience: Audience, Subject: pick("subject", "cust-001", "cust-002"), Expires: 1 << 30,
		Roles: pick("roles", "customer", "customer", "admin", "admin,customer", "customer,ghost", "ghost", "")}
	if strange {
		// Two at most, so that the order of the checks counts and each still decides.
		for range rapid.IntRange(1, 2).Draw(t, "oddities") {
			c.distort(t)
		}
	}
	if c.Method == http.MethodPost || odd("body") {
		c.Body = rapid.SampledFrom([]string{noteSchema, noteSchema, noteSchema, "", `{"n":"1"}`, `{"n":1,"n":2}`, `{"n":`,
			`{"n":1,"more":"` + strings.Repeat("x", noteCeiling) + `"}`, strings.Repeat(" ", 16385)}).Draw(t, "body")
		c.Media = pick("media", "application/json", "application/json", "application/json", "text/plain")
		c.Encoded = pick("encoding", "", "", "identity", "gzip")
	}
	return c
}

// distort changes one thing about the credential.
func (c *call) distort(t *rapid.T) {
	switch rapid.IntRange(0, 8).Draw(t, "oddity") {
	case 0:
		c.Scheme = rapid.SampledFrom([]string{"bearer", "Basic", ""}).Draw(t, "scheme")
	case 1:
		c.Twice = true
	case 2:
		c.Token.Kid = "k2"
	case 3:
		c.Token.Signer = 1
	case 4:
		c.Token.Issuer = "other"
	case 5:
		c.Token.Audience = "other"
	case 6:
		c.Token.Expires = rapid.SampledFrom([]int64{30, -60}).Draw(t, "expires")
	case 7:
		c.Token.Starts = rapid.SampledFrom([]int64{30, 90}).Draw(t, "starts")
	default:
		c.Token.Extra = true
	}
}

func (m *decisionMachine) send(c call) *httptest.ResponseRecorder {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if c.Abandoned {
		cancel()
	}
	var body io.Reader
	if c.Body != "" {
		body = strings.NewReader(c.Body)
	}
	r := httptest.NewRequestWithContext(ctx, c.Method, c.Path, body)
	r.RemoteAddr = net.JoinHostPort(c.Peer, "4000")
	r.Header.Set("X-Gateway-Subject", "forged")
	r.Header.Set("X-Gateway-Roles", "admin")
	r.Header.Set("X-Request-Id", "forged")
	set := func(name, value string) {
		if value != "" {
			r.Header.Add(name, value)
		}
	}
	set("X-Forwarded-For", c.Visitor)
	set("Content-Type", c.Media)
	set("Content-Encoding", c.Encoded)
	if c.Upgrade {
		set("Upgrade", "websocket")
	}
	if c.Scheme != "" {
		credential := c.Scheme + " " + m.ring.token(m.t, m.epoch, c.Token)
		set("Authorization", credential)
		if c.Twice {
			set("Authorization", credential)
		}
	}
	m.reached, m.payload = nil, ""
	w := httptest.NewRecorder()
	m.handler.ServeHTTP(w, r)
	return w
}
