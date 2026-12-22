// The refusals that the services share with the guard, by the code and the
// message that a client reads.

package services

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServicesShareGuardRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		media, body   string
		status        int
		code, message string
	}{
		{"application/json", strings.Repeat("x", 9), http.StatusRequestEntityTooLarge, "payload_too_large", "The request body is too large."},
		{"text/plain", "{}", http.StatusUnsupportedMediaType, "unsupported_media_type", "Send a JSON request body."},
	} {
		r := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(tc.body))
		r.Header.Set("Content-Type", tc.media)
		var value struct{}
		res := decodeBody(r, []byte(tc.body), 8, &value)
		if res == nil {
			t.Errorf("%s was accepted", tc.code)
			continue
		}
		w := httptest.NewRecorder()
		writeJSON(w, *res)
		want := `{"error":"` + tc.code + `","message":"` + tc.message + `"}`
		if got := strings.TrimSpace(w.Body.String()); w.Code != tc.status || got != want {
			t.Errorf("answer %d %s, want %d %s", w.Code, got, tc.status, want)
		}
	}
}
