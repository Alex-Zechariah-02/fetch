// A later launch finishes a baseline an interrupted first launch left
// unconfirmed, as the gateway's status says, and a launch that confirmed it
// leaves the marker that spares later launches the password.

package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeAdmin answers the Admin API calls of a resumed launch with status as
// GET /admin/status and records every change it is sent.
func fakeAdmin(t *testing.T, status string) (*adminClient, *[]string) {
	t.Helper()
	var changes []string
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		switch route {
		case "POST /admin/session":
			http.SetCookie(w, &http.Cookie{Name: adminSessionCookie, Value: "session"})
			w.WriteHeader(http.StatusCreated)
			writeAnswer(t, w, `{"csrf_token":"csrf"}`)
			return
		case "DELETE /admin/session":
			w.WriteHeader(http.StatusNoContent)
			return
		case "GET /admin/status":
			writeAnswer(t, w, status)
			return
		case "GET /admin/policy":
			if strings.Contains(status, `"confirmed":3`) {
				w.Header().Set("ETag", `"r3"`)
				doc := denyAll(baselinePolicy(resolved))
				if strings.Contains(status, `"foreign":true`) {
					doc = baselinePolicy(resolved)
				}
				encodeAnswer(t, w, map[string]any{"id": 3, "origin": "recovery_base", "document": doc})
				return
			}
			if strings.Contains(status, `"confirmed":2`) {
				w.Header().Set("ETag", `"r2"`)
				doc := baselinePolicy(resolved)
				if strings.Contains(status, `"foreign":true`) {
					doc = denyAll(doc)
				}
				encodeAnswer(t, w, map[string]any{"id": 2, "origin": "publish", "parent": 1, "document": doc})
				return
			}
			w.Header().Set("ETag", `"r1"`)
			encodeAnswer(t, w, map[string]any{"id": 1, "origin": "genesis", "document": denyAll(baselinePolicy(resolved))})
			return
		case "GET /admin/revisions/1":
			encodeAnswer(t, w, map[string]any{"id": 1, "origin": "genesis"})
			return
		case "GET /admin/provisional":
			w.Header().Set("ETag", `"p2"`)
			writeAnswer(t, w, `{"activation":{"revision":2}}`)
			return
		}
		changes = append(changes, route)
		switch route {
		case "POST /admin/candidates":
			readBody(t, r)
			w.WriteHeader(http.StatusCreated)
			writeAnswer(t, w, `{"candidate":{"id":7,"checksum":"c"}}`)
		case "POST /admin/provisional":
			tag, answer := `"r1"`, `{"provisional":2}`
			if strings.Contains(status, `"confirmed":3`) {
				tag, answer = `"r3"`, `{"provisional":4}`
			}
			w.Header().Set("ETag", tag)
			writeAnswer(t, w, answer)
		case "POST /admin/provisional/confirm":
			answer := `{"revision":2,"disposition":"confirmed"}`
			if strings.Contains(status, `"confirmed":3`) {
				answer = `{"revision":4,"disposition":"confirmed"}`
			}
			writeAnswer(t, w, answer)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	trace(t, server)
	server.Start()
	t.Cleanup(server.Close)
	return adminAt(strings.TrimPrefix(server.URL, "http://")), &changes
}

// baselineState is a deployment folder holding the baseline setup wrote.
func baselineState(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, baselineFile), indented(baselinePolicy(resolved)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, denyAllFile), indented(denyAll(baselinePolicy(resolved))), 0o600); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestResumeFinishesUnconfirmedBaseline(t *testing.T) {
	t.Parallel()
	activation := []string{"POST /admin/candidates", "POST /admin/provisional", "POST /admin/provisional/confirm"}
	for _, tc := range []struct {
		name    string
		status  string
		changes []string
		marked  bool
		refusal error
	}{
		{"deny-all genesis only", `{"state":"normal","confirmed":1}`, activation, true, nil},
		{"baseline confirmed before the marker", `{"state":"normal","confirmed":2}`, nil, true, nil},
		{"missing confirmed revision", `{}`, nil, false, errNoRevision},
		{"zero confirmed revision", `{"state":"normal","confirmed":0}`, nil, false, errNoRevision},
		{"foreign confirmed revision", `{"state":"normal","confirmed":2,"foreign":true}`, nil, false, errPolicyMismatch},
		{"deny-all recovery base", `{"state":"normal","confirmed":3}`, activation, true, nil},
		{"recovery base not deny-all", `{"state":"normal","confirmed":3,"foreign":true}`, nil, false, errPolicyMismatch},
		{"activation waiting", `{"state":"normal","confirmed":1,"provisional":2,"deadline":"2026-11-29T12:00:00Z"}`, nil, false, errActivationWaiting},
		{"authority unreadable", `{"state":"normal","stored_authority":"unreadable"}`, nil, false, errStoredUnreadable},
	} {
		state := baselineState(t)
		admin, changes := fakeAdmin(t, tc.status)
		asked := 0
		err := resumeGateway(admin, state, func() (string, error) {
			asked++
			return "password", nil
		})
		if !errors.Is(err, tc.refusal) {
			t.Errorf("%s: %v, want refusal %q", tc.name, err, tc.refusal)
		}
		if asked != 1 || !slices.Equal(*changes, tc.changes) {
			t.Errorf("%s: asked %d times, changes %v, want once and %v", tc.name, asked, *changes, tc.changes)
		}
		if _, err := os.Lstat(filepath.Join(state, confirmedFile)); (err == nil) != tc.marked {
			t.Errorf("%s: marker present %v, want %v", tc.name, err == nil, tc.marked)
		}
	}
}

func TestResumeWithMarkerAsksNothing(t *testing.T) {
	t.Parallel()
	state := baselineState(t)
	if err := os.WriteFile(filepath.Join(state, confirmedFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	admin, changes := fakeAdmin(t, `{"state":"normal","confirmed":1}`)
	err := resumeGateway(admin, state, func() (string, error) { return "", errors.New("asked for a password") })
	if err != nil || len(*changes) != 0 {
		t.Errorf("a confirmed deployment: %v, changes %v", err, *changes)
	}
}
