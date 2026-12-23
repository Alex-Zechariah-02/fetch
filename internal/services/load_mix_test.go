// Load mixes: the k6 files in fetch/load hold copies of the services' seed
// data — the operation paths, the request bodies and the callers' accounts —
// and the status each kind wants, where each run counts a refusal as a
// result. This test compares every kind of every mix with the services: a
// refusal against the roles of its operation, each other kind against a
// standalone service's real answer.

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A loadKind is one request kind of a load mix: the operation's method and
// path, the caller (as), the name of the body to send and the status the run
// wants as this kind's result.
type loadKind struct {
	Class  string `json:"class"`
	Method string `json:"method"`
	Path   string `json:"path"`
	As     string `json:"as"`
	Body   string `json:"body"`
	Expect int    `json:"expect"`
}

// A loadMix is one file of fetch/load: its kinds, the named bodies and the
// stock item each merchant reads (merchant_items, by merchant ID).
type loadMix struct {
	Name   string                     `json:"name"`
	Kinds  []loadKind                 `json:"kinds"`
	Bodies map[string]json.RawMessage `json:"bodies"`
	Items  map[string]string          `json:"merchant_items"`
}

// callerRole is the role a kind's caller asks for: none asks anonymously,
// and the limited account is a customer.
func callerRole(as string) (string, bool) {
	switch as {
	case "customer", "limited":
		return "CUSTOMER", true
	case "merchant":
		return "MERCHANT", true
	case "none":
		return "", true
	}
	return "", false
}

// merchantUser is the seed user whose Merchant is merchant.
func merchantUser(merchant string) (User, bool) {
	for _, user := range Users() {
		if user.Merchant != nil && *user.Merchant == merchant {
			return user, true
		}
	}
	return User{}, false
}

func TestLoadMixesMatchTheServices(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(filepath.Join("..", "..", "load"))
	if err != nil {
		t.Fatalf("fetch/load: %v", err)
	}
	var files []string
	for _, entry := range entries {
		// demo tokens can write tokens.json into fetch/load, next to the mixes.
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") && entry.Name() != "stack.json" && entry.Name() != "tokens.json" {
			files = append(files, entry.Name())
		}
	}
	if len(files) < 3 {
		t.Fatalf("fetch/load holds %d mix files; the test wants at least three", len(files))
	}
	inventory, orders := newCommerce(t)
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join("..", "..", "load", file))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		var mix loadMix
		if err := json.Unmarshal(data, &mix); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if len(mix.Kinds) == 0 {
			t.Fatalf("%s: the mix lists no request", file)
		}
		name := mix.Name
		if name == "" {
			name = file
		}
		t.Run(name, func(t *testing.T) {
			for i, kind := range mix.Kinds {
				t.Run(fmt.Sprintf("%02d %s %s", i+1, kind.Method, kind.Path), func(t *testing.T) {
					checkKind(t, mix, kind, inventory, orders)
				})
			}
		})
	}
}

// checkKind compares one kind with the services: a refusal against the roles
// of its operation, any other kind against the service's real answer.
func checkKind(t *testing.T, mix loadMix, kind loadKind, inventory, orders *Service) {
	t.Helper()
	path, _, _ := strings.Cut(kind.Path, "?")
	if strings.Contains(path, "{item}") {
		item := ""
		for _, item = range mix.Items {
			break
		}
		if item == "" {
			t.Fatalf("%s: no entry of merchant_items fills {item}", kind.Path)
		}
		path = strings.ReplaceAll(path, "{item}", item)
	}
	permitted, found := rolesPermitted(kind.Method, path)
	if !found {
		t.Fatalf("%s %s: no operation routes it", kind.Method, path)
	}
	role, known := callerRole(kind.As)
	if !known {
		t.Fatalf("%s %s: as %q is not a caller the mixes define", kind.Method, kind.Path, kind.As)
	}
	if kind.As == "none" && len(permitted) > 0 {
		if kind.Expect != http.StatusUnauthorized {
			t.Errorf("%s %s as none: the operation permits %q, so a run wants a refusal; expect = %d, want %d", kind.Method, kind.Path, permitted, kind.Expect, http.StatusUnauthorized)
		}
		return
	}
	if role != "" && !slices.Contains(permitted, role) {
		if kind.Expect != http.StatusForbidden {
			t.Errorf("%s %s as %s: the operation permits %q, expect = %d, want %d", kind.Method, kind.Path, kind.As, permitted, kind.Expect, http.StatusForbidden)
		}
		return
	}
	if kind.As == "limited" {
		if kind.Expect != http.StatusTooManyRequests {
			t.Errorf("%s %s as limited: the operation permits %q, expect = %d, want %d", kind.Method, kind.Path, permitted, kind.Expect, http.StatusTooManyRequests)
		}
		return
	}
	service := orders
	switch {
	case strings.HasPrefix(path, "/inventory/"):
		service = inventory
	case strings.HasPrefix(path, "/orders"):
	default:
		t.Fatalf("%s %s: no service answers it", kind.Method, path)
	}
	body := ""
	if kind.Body != "" {
		raw, found := mix.Bodies[kind.Body]
		if !found {
			t.Fatalf("%s %s: bodies has no %q", kind.Method, kind.Path, kind.Body)
		}
		body = string(raw)
	}
	send := func(subject, roles, requestPath string) *httptest.ResponseRecorder {
		f := fixture{method: kind.Method, path: requestPath, body: body, subject: subject, roles: roles}
		if f.body != "" {
			f.key = randomID()
		}
		return serviceRequest(service, f)
	}
	switch kind.As {
	case "merchant":
		for merchant, item := range mix.Items {
			user, found := merchantUser(merchant)
			if !found {
				t.Errorf("no seed user is the merchant %s", merchant)
				continue
			}
			request := strings.ReplaceAll(kind.Path, "{item}", item)
			w := send(user.ID, "MERCHANT", request)
			var answer struct {
				Stock *int `json:"stock"`
			}
			if w.Code != kind.Expect {
				t.Errorf("%s %s as %s: %d %s, expect %d", kind.Method, request, user.ID, w.Code, w.Body, kind.Expect)
			} else if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Stock == nil {
				t.Errorf("%s %s as %s: the answer %s has no stock number", kind.Method, request, user.ID, w.Body)
			}
		}
	default:
		subject := ""
		if kind.As == "customer" {
			subject = "cust-001"
		}
		w := send(subject, role, kind.Path)
		if w.Code != kind.Expect {
			t.Errorf("%s %s as %s: %d %s, expect %d", kind.Method, kind.Path, kind.As, w.Code, w.Body, kind.Expect)
		}
	}
}
