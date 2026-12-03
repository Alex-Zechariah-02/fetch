// Interrupted container setup resumes with the existing administrator and
// confirms the original baseline, or names the recovery of a half-made state.

package main

import (
	"bufio"
	"encoding/json"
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

func resumedPrepare(t *testing.T, mode string) {
	t.Helper()
	state := baselineState(t)
	var enrolled, genesis, confirmed atomic.Int32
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
			enrolled.Add(1)
			w.WriteHeader(http.StatusConflict)
		case "POST /admin/genesis":
			genesis.Add(1)
			writeAnswer(t, w, `{"revision":1}`)
		case "GET /admin/status":
			writeAnswer(t, w, `{"confirmed":1}`)
		case "GET /admin/policy":
			w.Header().Set("ETag", `"r1"`)
			encodeAnswer(t, w, map[string]any{"id": 1, "document": denyAll(baselinePolicy())})
		case "POST /admin/candidates":
			w.WriteHeader(http.StatusCreated)
			writeAnswer(t, w, `{"candidate":{"id":7,"checksum":"c"}}`)
		case "POST /admin/provisional":
			w.Header().Set("ETag", `"r1"`)
			writeAnswer(t, w, `{"provisional":2}`)
		case "POST /admin/provisional/confirm":
			confirmed.Add(1)
			writeAnswer(t, w, `{"revision":2,"disposition":"confirmed"}`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	listen, input := adminListen, stdinLines
	t.Cleanup(func() { adminListen, stdinLines = listen, input })
	adminListen = strings.TrimPrefix(server.URL, "http://")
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
	if enrolled.Load() != 0 || genesis.Load() != wantGenesis || confirmed.Load() != 1 {
		t.Fatalf("prepare sent %d enrolments, %d genesis requests and %d confirmations", enrolled.Load(), genesis.Load(), confirmed.Load())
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
	listen := adminListen
	t.Cleanup(func() { adminListen = listen })
	adminListen = strings.TrimPrefix(server.URL, "http://")
	err := prepare([]string{"-certs", state})
	if err == nil || !strings.Contains(err.Error(), "docker compose down -v") || !strings.Contains(err.Error(), "install") {
		t.Fatalf("prepare on a half-made gateway state: %v", err)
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
