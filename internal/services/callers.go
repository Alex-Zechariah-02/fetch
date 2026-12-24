// The calls between services and their keys: which service calls which
// (Orders calls Inventory, Reports and Support call Orders), the internal
// endpoints each caller may use, the key files a service reads (its own and
// those of the callers it accepts), and the caller a request's key names.

package services

import (
	"bytes"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Alex-Zechariah-02/fetch/internal/trusted"
)

// Shared length bounds for control secrets and inter-service keys.
const (
	minSecret = 32
	maxSecret = 4096
)

// keyHeader carries the calling service's key on an internal call.
const keyHeader = "X-Service-Key"

// The internal paths the calls between services use: one text each, shared
// by the grants below and the callers and handlers of the calls.
const (
	reservationsPath  = "/internal/reservations"
	reconcilePath     = reservationsPath + "/reconcile"
	reservationPrefix = reservationsPath + "/"
	commitSuffix      = "/commit"
	merchantPrefix    = "/internal/merchants/"
	internalOrders    = "/internal/orders"
	orderPath         = internalOrders + "/"
)

// callees maps each calling service to the one service it calls.
func callees() map[string]string {
	return map[string]string{"orders": "inventory", "reports": "orders", "support": "orders"}
}

// Callee names the one service name calls, or false when it calls none.
func Callee(name string) (string, bool) {
	callee, calls := callees()[name]
	return callee, calls
}

// Callers are the services that call another, each with its own key, sorted.
func Callers() []string {
	names := make([]string, 0, len(callees()))
	for caller := range callees() {
		names = append(names, caller)
	}
	slices.Sort(names)
	return names
}

// needs names the keys service name holds, sorted: its own when it calls
// another service, and that of each caller it accepts.
func needs(name string) []string {
	var names []string
	for caller, callee := range callees() {
		if caller == name || callee == name {
			names = append(names, caller)
		}
	}
	slices.Sort(names)
	return names
}

func called(name string) bool {
	for _, callee := range callees() {
		if callee == name {
			return true
		}
	}
	return false
}

// permitted reports whether caller may make this internal call: Orders
// places, releases, commits and reconciles reservations and reads one merchant
// at Inventory, Reports reads the order list and Support one order at Orders.
// Each grant names its endpoints, so a new internal endpoint is refused
// until a caller is granted it.
func permitted(caller, method, path string) bool {
	for _, g := range grants() {
		if g.caller == caller && g.allows(method, path) {
			return true
		}
	}
	return false
}

// A grant is one internal call a caller may make: its method and its path,
// where a "*" stands for one ID.
type grant struct {
	caller, method, path string
	// maxBytes is the largest body the call decodes.
	maxBytes int
}

// grants is the one table of internal calls each caller may make.
func grants() []grant {
	return []grant{
		{"orders", http.MethodPost, reservationsPath, reservationBody},
		{"orders", http.MethodDelete, reservationPrefix + "*", 0},
		{"orders", http.MethodPost, reservationPrefix + "*" + commitSuffix, 0},
		{"orders", http.MethodPost, reconcilePath, orderBody},
		{"orders", http.MethodGet, merchantPrefix + "*", 0},
		{"reports", http.MethodGet, internalOrders, 0},
		{"support", http.MethodGet, orderPath + "*", 0},
	}
}

// allows reports whether method and path are the granted call: a path
// without "*" is taken literally, and a "*" stands for one ID, non-empty
// and without a slash, as oneID decides.
func (g grant) allows(method, path string) bool {
	if g.method != method {
		return false
	}
	prefix, suffix, wildcard := strings.Cut(g.path, "*")
	if !wildcard {
		return path == g.path
	}
	base, ok := strings.CutSuffix(path, suffix)
	return ok && single(base, prefix)
}

func single(path, prefix string) bool {
	_, ok := oneID(path, prefix)
	return ok
}

func KeyFile(name string) string {
	return name + ".key"
}

// ReadKeys reads, from folder, the key file <service>.key of each key that
// service name holds, each readable by its owner only.
func ReadKeys(folder, name string) (map[string][]byte, error) {
	keys := map[string][]byte{}
	for _, key := range needs(name) {
		data, err := readBoundedFile(filepath.Join(folder, KeyFile(key)), trusted.Private)
		if err != nil {
			return nil, fmt.Errorf("reading the %s key: %w", key, err)
		}
		keys[key] = bytes.TrimSpace(data)
	}
	return keys, nil
}

// checkKeys refuses keys unless they are exactly the ones service name
// holds, each 32 to 4096 bytes and legal in an X-Service-Key header,
// with no two the same, so a key names one caller.
func checkKeys(name string, keys map[string][]byte) error {
	want := needs(name)
	if len(keys) != len(want) {
		return fmt.Errorf("%s takes the keys of %v, no others", name, want)
	}
	for i, key := range want {
		value, found := keys[key]
		if !found {
			return fmt.Errorf("%s takes the keys of %v; the %s key is missing", name, want, key)
		}
		if len(value) < minSecret || len(value) > maxSecret {
			return fmt.Errorf("the %s key must contain %d to %d bytes", key, minSecret, maxSecret)
		}
		for _, octet := range value {
			if (octet < ' ' || octet == 0x7f) && octet != '\t' {
				return fmt.Errorf("the %s key is not a legal %s header value", key, keyHeader)
			}
		}
		for _, other := range want[i+1:] {
			if bytes.Equal(value, keys[other]) {
				return errors.New("each service needs its own key: " + key + " and " + other + " share one")
			}
		}
	}
	return nil
}

// caller is the service whose key the request carries, compared in constant
// time against every accepted caller.
func (s *Service) caller(r *http.Request) (string, bool) {
	values := r.Header.Values(keyHeader)
	if len(values) != 1 {
		return "", false
	}
	found := ""
	for name, key := range s.callers {
		if subtle.ConstantTimeCompare([]byte(values[0]), key) == 1 {
			found = name
		}
	}
	return found, found != ""
}
