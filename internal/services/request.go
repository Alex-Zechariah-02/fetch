// Request reading shared by the Fetch services: bounded strict JSON bodies,
// queries, pagination and small field checks.

package services

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Alex-Zechariah-02/apiward/policy"
	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

func decodeBody(r *http.Request, body []byte, limit int, value any) *result {
	if len(body) > limit {
		v := shared(http.StatusRequestEntityTooLarge, guard.TooLarge)
		return &v
	}
	if !policy.IsJSONMedia(r.Header.Values("Content-Type")) {
		v := shared(http.StatusUnsupportedMediaType, guard.MediaType)
		return &v
	}
	// The member names are checked by one token walk before the typed decode:
	// no repeated or uppercase names, no null, at most policy.MaxJSONDepth levels.
	if !utf8.Valid(body) || policy.HasLoneSurrogate(body) || !strictObject(body) {
		v := failure(http.StatusBadRequest, "invalid_request", "The JSON request is invalid.", "")
		return &v
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil {
		v := failure(http.StatusBadRequest, "invalid_request", "The JSON request is invalid.", "")
		return &v
	}
	if _, err := decoder.Token(); err != io.EOF {
		v := failure(http.StatusBadRequest, "invalid_request", "Send exactly one JSON value.", "")
		return &v
	}
	return nil
}

// strictObject reports that data is one JSON object whose member names, at
// every level, are lowercase letters, digits and underscores, never repeated
// within an object, with no null value and at most policy.MaxJSONDepth levels:
// the service contracts' names only, and one meaning for every reader.
func strictObject(data []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	// names holds each open level's member names; nil for an array.
	names := [][]string{{}}
	expectName := true
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return len(names) == 0
		}
		// Nothing may follow the one object, and null is refused.
		if err != nil || token == nil || len(names) == 0 {
			return false
		}
		top := len(names) - 1
		if expectName {
			if delim, ok := token.(json.Delim); ok && delim == '}' {
				names = names[:top]
				expectName = len(names) > 0 && names[len(names)-1] != nil
				continue
			}
			name, ok := token.(string)
			if !ok || !memberName(name) || slices.Contains(names[top], name) {
				return false
			}
			names[top] = append(names[top], name)
			expectName = false
			continue
		}
		switch token {
		case json.Delim('{'):
			if len(names) >= policy.MaxJSONDepth {
				return false
			}
			names = append(names, []string{})
			expectName = true
			continue
		case json.Delim('['):
			if len(names) >= policy.MaxJSONDepth {
				return false
			}
			names = append(names, nil)
			continue
		case json.Delim(']'):
			names = names[:top]
		}
		expectName = len(names) > 0 && names[len(names)-1] != nil
	}
}

// memberName accepts the contracts' member names.
func memberName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func query(r *http.Request, names ...string) (url.Values, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, false
	}
	for name, list := range values {
		if len(list) != 1 || !slices.Contains(names, name) {
			return nil, false
		}
	}
	return values, true
}

// pagination reads limit (1 to 100, def when absent) and the after cursor.
func pagination(q url.Values, def int) (int, string, bool) {
	n := def
	var err error
	if text := q.Get("limit"); text != "" {
		n, err = strconv.Atoi(text)
		if strconv.Itoa(n) != text {
			return 0, "", false
		}
	}
	return n, q.Get("after"), err == nil && n >= 1 && n <= maxPage
}

// paged answers one page of a list: at most n of items under name, and the
// next cursor, the page's last ID, when items holds one more.
func paged[T any](name string, items []T, n int, id func(T) string) map[string]any {
	response := map[string]any{name: items[:min(n, len(items))]}
	if len(items) > n {
		response["next"] = id(items[n-1])
	}
	return response
}
func invalidQuery() result {
	return failure(http.StatusBadRequest, "invalid_query", "Check the query parameters.", "")
}
func length(value string, min, max int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) >= min && utf8.RuneCountInString(value) <= max
}

// hasRole reports role in the comma-separated roles header, without
// splitting it into a new slice.
func hasRole(r *http.Request, role string) bool {
	rest := r.Header.Get(policy.RolesHeader)
	for rest != "" {
		var name string
		name, rest, _ = strings.Cut(rest, ",")
		if name == role {
			return true
		}
	}
	return false
}

const (
	minKey = 16
	maxKey = 64
)

func idempotencyKey(value string) bool {
	if len(value) < minKey || len(value) > maxKey {
		return false
	}
	for _, c := range value {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}
