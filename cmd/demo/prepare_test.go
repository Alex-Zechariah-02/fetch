// Interrupted container setup resumes with the existing administrator and
// confirms the original baseline, or names the recovery of a half-made state.

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPrepareResumesWithExistingAdministrator(t *testing.T) {
	// Serial: prepare uses process-wide Admin API and console input settings.
	for _, mode := range []string{"bootstrap_locked", "normal"} {
		t.Run(mode, func(t *testing.T) { resumedPrepare(t, mode) })
	}
}

// setupCalls counts what a setup asked the stand-in Admin API to change.
type setupCalls struct{ enrolled, genesis, confirmed atomic.Int32 }

// setupAdmin serves, at the process-wide Admin API address, a gateway in mode
// that answers an enrolment with status and takes the baseline.
func setupAdmin(t *testing.T, mode string, status int) *setupCalls {
	t.Helper()
	calls := &setupCalls{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /admin/health":
			encodeAnswer(t, w, map[string]string{"state": mode})
		case "POST /admin/session":
			http.SetCookie(w, &http.Cookie{Name: adminSessionCookie, Value: "session"})
			w.WriteHeader(http.StatusCreated)
			writeAnswer(t, w, `{"csrf_token":"csrf"}`)
		case "DELETE /admin/session":
			w.WriteHeader(http.StatusNoContent)
		case "POST /admin/enrol":
			calls.enrolled.Add(1)
			w.WriteHeader(status)
		case "POST /admin/genesis":
			calls.genesis.Add(1)
			writeAnswer(t, w, `{"revision":1}`)
		case "GET /admin/status":
			writeAnswer(t, w, `{"confirmed":1}`)
		case "GET /admin/policy":
			w.Header().Set("ETag", `"r1"`)
			encodeAnswer(t, w, map[string]any{"id": 1, "origin": "genesis", "document": denyAll(baselinePolicy(resolved))})
		case "POST /admin/candidates":
			readBody(t, r)
			w.WriteHeader(http.StatusCreated)
			writeAnswer(t, w, `{"candidate":{"id":7,"checksum":"c"}}`)
		case "POST /admin/provisional":
			w.Header().Set("ETag", `"r1"`)
			writeAnswer(t, w, `{"provisional":2}`)
		case "POST /admin/provisional/confirm":
			calls.confirmed.Add(1)
			writeAnswer(t, w, `{"revision":2,"disposition":"confirmed"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	listen := resolved.admin
	t.Cleanup(func() { resolved.admin = listen })
	resolved.admin = strings.TrimPrefix(server.URL, "http://")
	return calls
}

func resumedPrepare(t *testing.T, mode string) {
	t.Helper()
	state := baselineState(t)
	calls := setupAdmin(t, mode, http.StatusConflict)
	input := stdinLines
	t.Cleanup(func() { stdinLines = input })
	inputText := "existing admin password\n"
	var wantGenesis int32
	if mode == "bootstrap_locked" {
		inputText = "\n" + inputText
		wantGenesis = 1
	}
	stdinLines = bufio.NewReader(strings.NewReader(inputText))
	if err := prepare([]string{"-certs", state}); err != nil {
		t.Fatalf("prepare refused to resume with an existing administrator: %v", err)
	}
	if calls.enrolled.Load() != 0 || calls.genesis.Load() != wantGenesis || calls.confirmed.Load() != 1 {
		t.Fatalf("prepare sent %d enrolments, %d genesis requests and %d confirmations", calls.enrolled.Load(), calls.genesis.Load(), calls.confirmed.Load())
	}
}

func TestPrepareNamesRecoveryForHalfMadeState(t *testing.T) {
	// Serial: prepare uses the process-wide Admin API address.
	state := baselineState(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method+" "+r.URL.Path != "GET /admin/health" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// A crash during install leaves a database startup refuses; health reports unavailable with 503.
		w.WriteHeader(http.StatusServiceUnavailable)
		writeAnswer(t, w, `{"state":"unavailable"}`)
	}))
	t.Cleanup(server.Close)
	listen := resolved.admin
	t.Cleanup(func() { resolved.admin = listen })
	resolved.admin = strings.TrimPrefix(server.URL, "http://")
	err := prepare([]string{"-certs", state})
	if err == nil || !errors.Is(err, errUnavailable) {
		t.Fatalf("prepare on a half-made gateway state: %v", err)
	}
}

// readBody takes a policy before the answer: Windows can reset a connection
// that the server closes while part of the request is still unread.
func readBody(t *testing.T, r *http.Request) {
	t.Helper()
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		t.Errorf("read the test request: %v", err)
	}
}

func writeAnswer(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if _, err := w.Write([]byte(body)); err != nil {
		t.Errorf("write the test answer: %v", err)
	}
}

func encodeAnswer(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("encode the test answer: %v", err)
	}
}
