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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		switch route {
		case "POST /admin/session":
			http.SetCookie(w, &http.Cookie{Name: adminSessionCookie, Value: "session"})
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"csrf_token":"csrf"}`))
			return
		case "DELETE /admin/session":
			w.WriteHeader(http.StatusNoContent)
			return
		case "GET /admin/status":
			w.Write([]byte(status))
			return
		case "GET /admin/policy":
			w.Header().Set("ETag", `"r1"`)
			w.Write([]byte("{}"))
			return
		case "GET /admin/provisional":
			w.Header().Set("ETag", `"p2"`)
			w.Write([]byte(`{"activation":{"revision":2}}`))
			return
		}
		changes = append(changes, route)
		switch route {
		case "POST /admin/candidates":
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"candidate":{"id":7,"checksum":"c"}}`))
		case "POST /admin/provisional", "POST /admin/provisional/confirm":
			w.Write([]byte("{}"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return newAdminClientAt(strings.TrimPrefix(server.URL, "http://")), &changes
}

// baselineState is a deployment folder holding the baseline setup wrote.
func baselineState(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, baselineFile), indented(baselinePolicy()), 0o600); err != nil {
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
		refusal string
	}{
		{"deny-all genesis only", `{"state":"normal","confirmed":1}`, activation, true, ""},
		{"baseline confirmed before the marker", `{"state":"normal","confirmed":2}`, nil, true, ""},
		{"activation waiting", `{"state":"normal","confirmed":1,"provisional":2,"deadline":"2026-11-29T12:00:00Z"}`, nil, false, "Changes page"},
		{"authority unreadable", `{"state":"normal","stored_authority":"unreadable"}`, nil, false, "could not read"},
	} {
		state := baselineState(t)
		admin, changes := fakeAdmin(t, tc.status)
		asked := 0
		err := resumeGateway(admin, state, func() (string, error) {
			asked++
			return "password", nil
		})
		if tc.refusal == "" && err != nil || tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)) {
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
