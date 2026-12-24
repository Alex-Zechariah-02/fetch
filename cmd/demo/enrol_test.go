// The first administrator's enrolment when the gateway refuses the chosen
// password: only that refusal asks again, with the same secret.

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// enrolling is an Admin API that answers the enrolment of each password in
// refusals with its body and status 400, any other password with status, and
// records the passwords offered with secret.
func enrolling(t *testing.T, secret string, refusals map[string]string, status int) (*adminClient, *[]string) {
	t.Helper()
	var offered []string
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Name, Secret, Password string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != "/admin/enrol" || body.Name != upAdmin || body.Secret != secret {
			t.Errorf("%s %s for %q: %v, want one with the first secret", r.Method, r.URL.Path, body.Name, err)
		}
		offered = append(offered, body.Password)
		if refusal, refused := refusals[body.Password]; refused {
			w.WriteHeader(http.StatusBadRequest)
			writeAnswer(t, w, refusal)
			return
		}
		w.WriteHeader(status)
		writeAnswer(t, w, "{}")
	}))
	trace(t, server)
	server.Start()
	t.Cleanup(server.Close)
	return adminAt(strings.TrimPrefix(server.URL, "http://")), &offered
}

func TestEnrolmentAsksAgainForARefusedPassword(t *testing.T) {
	t.Parallel()
	const common, name = `{"error":"bad_request","field":"password","reason":"too_common"}`, `{"error":"bad_request","field":"name"}`
	for _, test := range []struct {
		name     string
		refusals map[string]string
		status   int
		answers  []string // what the next prompts return, then the end of the input
		offered  []string
		failed   int // the status of the returned refusal, or 0
	}{
		{"refused twice", map[string]string{"first": common, "second": common}, http.StatusCreated, []string{"second", "third"}, []string{"first", "second", "third"}, 0},
		{"input ended", map[string]string{"first": common}, http.StatusCreated, nil, []string{"first"}, http.StatusBadRequest},
		{"another field", map[string]string{"first": name}, http.StatusCreated, []string{"second"}, []string{"first"}, http.StatusBadRequest},
		{"wrong secret", nil, http.StatusUnauthorized, []string{"second"}, []string{"first"}, http.StatusUnauthorized},
	} {
		admin, offered := enrolling(t, "secret", test.refusals, test.status)
		accepted, err := admin.enrolChosen("secret", "first", func() (string, error) {
			if len(test.answers) == 0 {
				return "", io.EOF
			}
			next := test.answers[0]
			test.answers = test.answers[1:]
			return next, nil
		})
		var refused *statusError
		if test.failed == 0 {
			if err != nil || accepted != test.offered[len(test.offered)-1] {
				t.Errorf("%s: %q %v, want the last password", test.name, accepted, err)
			}
		} else if !errors.As(err, &refused) || refused.status != test.failed {
			t.Errorf("%s: %v, want the refusal with status %d", test.name, err, test.failed)
		}
		if !slices.Equal(*offered, test.offered) {
			t.Errorf("%s: offered %q, want %q", test.name, *offered, test.offered)
		}
	}
}
