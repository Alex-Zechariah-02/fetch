// Random sequences of requests, replacements of the blocked list and of the
// keys, waits and restarts on one guard, each answer compared with the model
// of machine_rules_test.go and, at each stop, each record too.

package guard

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

// decisionMachine runs one guard on its settings folder and the model beside it.
type decisionMachine struct {
	decisionModel
	t       *testing.T
	ring    *ring
	dir     string
	guard   *Guard
	handler http.Handler
	reached *http.Request // what the API's own handler received
	payload string
	last    call
	// The records that this run's log must hold, and those it can hold.
	records  map[string][]decided
	counts   map[string]uint64
	replaced []replacement
}

func (m *decisionMachine) start(t *rapid.T) {
	listed := []Key{}
	for _, kid := range slices.Sorted(maps.Keys(m.keys)) {
		listed = append(listed, Key{Kid: kid, PublicKeyFile: filepath.Join(m.dir, fmt.Sprintf("signer%d.pem", m.keys[kid]))})
	}
	data, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.dir, KeysFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	m.guard, err = New(context.Background(), Config{Dir: m.dir, API: "orders", Operations: modelOperations(), Roles: modelRoles(),
		Storage: Storage{MinFree: 1, Reserve: 1}, TrustedProxy: proxyPeer})
	if len(listed) == 0 {
		if err == nil {
			t.Fatal("the guard started without a trusted key")
		}
		m.keys = map[string]int{"k1": 0}
		m.start(t)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	m.handler = m.guard.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			body = []byte(err.Error())
		}
		m.reached, m.payload = r, string(body)
		w.WriteHeader(http.StatusOK)
	}))
	m.served = map[string][]int64{}
	m.records, m.counts, m.replaced = map[string][]decided{}, map[string]uint64{}, nil
}

// Request sends a new call or the last one, up to four times.
func (m *decisionMachine) Request(t *rapid.T) {
	if m.last.Method == "" || !rapid.Bool().Draw(t, "same call") {
		m.last = drawCall(t)
	}
	c := m.last
	for range rapid.IntRange(1, 4).Draw(t, "times") {
		m.ask(t, c)
	}
}

// ask sends c once and compares the whole answer.
func (m *decisionMachine) ask(t *rapid.T, c call) {
	want := m.decide(c, time.Now())
	w := m.send(c)
	id := w.Header().Get("X-Request-Id")
	if want.status == http.StatusOK && c.Abandoned && w.Code == http.StatusServiceUnavailable {
		refused := want
		refused.answerTo(refusedAt(stageLog, 503, "gateway_unavailable", "log_timeout"))
		want = refused
	}
	if w.Code != want.status || (m.reached != nil) != (want.status == http.StatusOK) {
		t.Fatalf("answer %d %s, handler reached %t, want %+v", w.Code, w.Body, m.reached != nil, want)
	}
	if want.counted {
		m.counts[want.reason]++
	} else {
		m.records[id] = append(m.records[id], want)
	}
	if want.status == http.StatusOK {
		m.forwarded(t, c, want, id)
		return
	}
	var refusal struct{ Error, Message string }
	if err := json.Unmarshal(w.Body.Bytes(), &refusal); err != nil || refusal.Error != want.code || refusal.Message == "" {
		t.Fatalf("refusal body %s, want code %s", w.Body, want.code)
	}
	m.headers(t, c, want, w.Header())
}

// forwarded checks what the API's own handler received.
func (m *decisionMachine) forwarded(t *rapid.T, c call, want decided, id string) {
	h := m.reached.Header
	if h.Get("X-Gateway-Subject") != want.subject || h.Get("X-Gateway-Roles") != strings.Join(want.roles, ",") || h.Get("X-Request-Id") != id || id == "forged" {
		t.Fatalf("the handler received %v, want subject %q, roles %v", h, want.subject, want.roles)
	}
	if m.payload != c.Body {
		t.Fatalf("the handler read %q, the client sent %q", m.payload, c.Body)
	}
}

// headers checks the fields that tell a refused client what to do.
func (m *decisionMachine) headers(t *rapid.T, c call, want decided, h http.Header) {
	_, allow, _ := route(c)
	switch want.status {
	case http.StatusUnauthorized:
		if h.Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("401 with WWW-Authenticate %q", h.Get("WWW-Authenticate"))
		}
	case http.StatusMethodNotAllowed:
		if h.Get("Allow") != allow {
			t.Fatalf("Allow %q, want %q", h.Get("Allow"), allow)
		}
	case http.StatusServiceUnavailable:
		if h.Get("Retry-After") != "1" {
			t.Fatalf("503 with Retry-After %q", h.Get("Retry-After"))
		}
	case http.StatusTooManyRequests:
		seconds, err := strconv.Atoi(h.Get("Retry-After"))
		if err != nil || seconds < 1 {
			t.Fatalf("429 with Retry-After %q", h.Get("Retry-After"))
		}
		op, _, _ := route(c)
		who := c.Token.Subject
		if len(op.Roles) == 0 {
			who = clientKey(c)
		}
		// The first whole second that admits the client, and no later one.
		at := time.Now().Add(time.Duration(seconds) * time.Second)
		if !m.passes(op, op.ID+" "+who, at) || seconds > 1 && m.passes(op, op.ID+" "+who, at.Add(-time.Second)) {
			t.Fatalf("Retry-After %d does not name the first second that admits", seconds)
		}
	}
}

func (m *decisionMachine) Wait(t *rapid.T) {
	synctest.Sleep(rapid.SampledFrom([]time.Duration{time.Millisecond, time.Second, 4 * time.Second, ruleWindow, 61 * time.Second}).Draw(t, "wait"))
}

// blockList is a request to replace the list; no subjects is a body that is refused.
type blockList struct {
	body     string
	subjects []string
}

// Block replaces the blocked list; a refused replacement changes nothing.
func (m *decisionMachine) Block(t *rapid.T) {
	list := rapid.SampledFrom([]blockList{{"[]", []string{}}, {`["cust-001"]`, []string{"cust-001"}}, {`["cust-002"]`, []string{"cust-002"}},
		{`["cust-001","cust-002"]`, []string{"cust-001", "cust-002"}}, {body: "null"}, {body: "{}"}, {body: `["cust-001"`}, {body: `["bad id"]`}}).Draw(t, "list")
	unwritable := rapid.IntRange(0, 4).Draw(t, "unwritable") == 4
	held := filepath.Join(m.dir, ".blocked.json.new", "held")
	if unwritable {
		// A folder that holds a file at the temporary name refuses the write.
		if err := os.MkdirAll(held, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	abandoned := rapid.IntRange(0, 4).Draw(t, "abandoned") == 4
	if abandoned {
		cancel()
	}
	w := httptest.NewRecorder()
	m.guard.Blocked(w, httptest.NewRequestWithContext(ctx, http.MethodPut, "/blocked", strings.NewReader(list.body)))
	want := http.StatusNoContent
	switch {
	case list.subjects == nil:
		want = http.StatusBadRequest
	case unwritable:
		want = http.StatusServiceUnavailable
	default:
		m.blocked = list.subjects
		sum := sha256.Sum256([]byte(list.body))
		m.replaced = append(m.replaced, replacement{sum: hex.EncodeToString(sum[:]), sure: w.Code == http.StatusNoContent})
		// Without its record the answer is 503, with the list in force.
		if abandoned && w.Code == http.StatusServiceUnavailable {
			want = w.Code
		}
	}
	if w.Code != want {
		t.Fatalf("PUT /blocked %s answered %d, want %d", list.body, w.Code, want)
	}
	if err := os.RemoveAll(filepath.Dir(held)); err != nil {
		t.Fatal(err)
	}
}

// Rekey restarts the API with other trusted keys; none at all is refused.
func (m *decisionMachine) Rekey(t *rapid.T) {
	m.stop(t)
	m.keys = rapid.SampledFrom([]map[string]int{{"k1": 0}, {"k1": 0, "k2": 1}, {"k1": 1}, {"k2": 0}, {}}).Draw(t, "keys")
	synctest.Sleep(time.Millisecond)
	m.start(t)
}

// Check compares the published size of the blocked list after each action.
func (m *decisionMachine) Check(t *rapid.T) {
	w := httptest.NewRecorder()
	m.guard.Status(w, httptest.NewRequest(http.MethodGet, "/guard", nil))
	if want := fmt.Sprintf(`"blocked_accounts":%d,`, len(m.blocked)); !bytes.Contains(w.Body.Bytes(), []byte(want)) {
		t.Fatalf("GET /guard: %s, want %s", w.Body, want)
	}
}

func TestDecisionMachine(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	keys := &ring{signed: map[ticket]string{}}
	public := [][]byte{}
	for range 2 {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		keys.keys = append(keys.keys, key)
		public = append(public, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	}
	rapid.Check(t, func(rt *rapid.T) {
		dir, err := os.MkdirTemp(root, "")
		if err != nil {
			rt.Fatal(err)
		}
		files := map[string][]byte{BlockedFile: []byte("[]")}
		for i, data := range public {
			files[fmt.Sprintf("signer%d.pem", i)] = data
		}
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				rt.Fatal(err)
			}
		}
		rapid.SyncTest(rt, func(rt *rapid.T) {
			m := &decisionMachine{t: t, ring: keys, dir: dir}
			m.epoch, m.keys = time.Now(), map[string]int{"k1": 0}
			m.start(rt)
			rt.Cleanup(func() {
				if err := m.guard.Close(); err != nil {
					rt.Logf("stop: %v", err)
				}
			})
			rt.Repeat(rapid.StateMachineActions(m))
			m.stop(rt)
		})
		if err := os.RemoveAll(dir); err != nil {
			rt.Fatal(err)
		}
	})
}
