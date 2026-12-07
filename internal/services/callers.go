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

// callees maps each calling service to the one service it calls.
func callees() map[string]string {
	return map[string]string{"orders": "inventory", "reports": "orders", "support": "orders"}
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

// called reports whether another service calls name.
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
	switch caller {
	case "orders":
		return reservations(method, path) || method == "GET" && single(path, "/internal/merchants/")
	case "reports":
		return method == "GET" && path == "/internal/orders"
	case "support":
		return method == "GET" && single(path, "/internal/orders/")
	}
	return false
}

// reservations reports whether method and path are one of Orders' calls to
// Inventory's reservations: place one, release one, commit one or reconcile them.
func reservations(method, path string) bool {
	switch method {
	case "POST":
		key, commit := strings.CutSuffix(path, "/commit")
		return path == "/internal/reservations" || path == "/internal/reservations/reconcile" || commit && single(key, "/internal/reservations/")
	case "DELETE":
		return single(path, "/internal/reservations/")
	}
	return false
}

// single reports whether path is prefix followed by one path segment.
func single(path, prefix string) bool {
	_, ok := oneID(path, prefix)
	return ok
}

// KeyFile is the file name of the internal call key of the service name.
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
