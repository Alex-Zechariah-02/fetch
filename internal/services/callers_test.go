// Tests of the keys between services: each caller is named by its own key,
// reaches only the internal endpoints it uses, and a service starts only with
// exactly the keys it holds.

package services

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// internalCall is an internal request to s carrying key, or none when empty.
func internalCall(s *Service, method, path string, key []byte) int {
	r := httptest.NewRequest(method, path, nil)
	if key != nil {
		r.Header.Set("X-Service-Key", string(key))
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Code
}

func TestInternalCallers(t *testing.T) {
	secrets := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	orders := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: unusedOrders})
	for _, tc := range []struct {
		name   string
		s      *Service
		method string
		path   string
		key    []byte
		status int
	}{
		{"reports reads the order list", orders, "GET", "/internal/orders", secrets.caller("reports"), http.StatusOK},
		{"support reads one order", orders, "GET", "/internal/orders/ORD-1001", secrets.caller("support"), http.StatusOK},
		{"support may not read a deeper order path", orders, "GET", "/internal/orders/ORD-1001/extra", secrets.caller("support"), http.StatusForbidden},
		{"support may not read the list", orders, "GET", "/internal/orders", secrets.caller("support"), http.StatusForbidden},
		{"reports may not read one order", orders, "GET", "/internal/orders/ORD-1001", secrets.caller("reports"), http.StatusForbidden},
		{"orders' own key is no caller of orders", orders, "GET", "/internal/orders", secrets.caller("orders"), http.StatusUnauthorized},
		{"the control secret is no service key", orders, "GET", "/internal/orders", secrets.control, http.StatusUnauthorized},
		{"no key", orders, "GET", "/internal/orders", nil, http.StatusUnauthorized},
		{"orders reads a merchant", inventory, "GET", "/internal/merchants/MER-001", secrets.caller("orders"), http.StatusOK},
		{"orders places a reservation", inventory, "POST", "/internal/reservations", secrets.caller("orders"), http.StatusBadRequest},
		{"orders releases a reservation", inventory, "DELETE", "/internal/reservations/reservation-none-01", secrets.caller("orders"), http.StatusOK},
		{"orders commits a reservation", inventory, "POST", "/internal/reservations/reservation-none-01/commit", secrets.caller("orders"), http.StatusNotFound},
		{"orders may not read a reservation", inventory, "GET", "/internal/reservations/reservation-none-01", secrets.caller("orders"), http.StatusForbidden},
		{"orders may not list merchants", inventory, "GET", "/internal/merchants", secrets.caller("orders"), http.StatusForbidden},
		{"orders may not call an undeclared endpoint", inventory, "POST", "/internal/stock", secrets.caller("orders"), http.StatusForbidden},
		{"orders may not commit with a deeper path", inventory, "POST", "/internal/reservations/a/b/commit", secrets.caller("orders"), http.StatusForbidden},
		{"reports may not call inventory", inventory, "GET", "/internal/merchants/MER-001", secrets.caller("reports"), http.StatusUnauthorized},
		{"support may not release a reservation", inventory, "DELETE", "/internal/reservations/reservation-none-01", secrets.caller("support"), http.StatusUnauthorized},
	} {
		if status := internalCall(tc.s, tc.method, tc.path, tc.key); status != tc.status {
			t.Errorf("%s: %d, want %d", tc.name, status, tc.status)
		}
	}
	// A service key opens no control listener.
	r := httptest.NewRequest(http.MethodGet, "/state", nil)
	r.Header.Set("Authorization", "Bearer "+string(secrets.caller("reports")))
	w := httptest.NewRecorder()
	orders.Control(secrets.control).ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("a service key opened the control listener: %d", w.Code)
	}
}

func TestServiceKeysExact(t *testing.T) {
	secrets := newSecrets()
	shared := map[string][]byte{"orders": secrets.caller("orders"), "reports": secrets.caller("reports"), "support": secrets.caller("reports")}
	extra := secrets.keys("inventory")
	extra["reports"] = secrets.caller("reports")
	newlineKey := []byte("0123456789abcdef\n0123456789abcdef")
	for name, cfg := range map[string]Config{
		"missing":     {Name: "inventory"},
		"extra":       {Name: "inventory", Keys: extra},
		"shared":      {Name: "orders", Keys: shared, InventoryURL: unusedOrders},
		"short":       {Name: "reports", Keys: map[string][]byte{"reports": []byte("short")}, OrdersURL: unusedOrders},
		"newline":     {Name: "reports", Keys: map[string][]byte{"reports": newlineKey}, OrdersURL: unusedOrders},
		"accounts":    {Name: "accounts", Keys: map[string][]byte{"orders": secrets.caller("orders")}},
		"wrong owner": {Name: "support", Keys: map[string][]byte{"reports": secrets.caller("reports")}, OrdersURL: unusedOrders},
	} {
		if _, err := New(t.Context(), cfg); err == nil {
			t.Errorf("%s keys accepted", name)
		}
	}
}

func TestCommandKeys(t *testing.T) {
	secrets := newSecrets()
	dir := t.TempDir()
	secret := filepath.Join(dir, "control.secret")
	if err := os.WriteFile(secret, secrets.control, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want error
	}{
		{[]string{"-service", "inventory", "-control-secret", secret}, errKeysRequired},
		{[]string{"-service", "inventory", "-control-secret", secret, "-keys", dir}, fs.ErrNotExist},
	} {
		err := Command(context.Background(), "", tc.args, io.Discard)
		if err == nil || !errors.Is(err, tc.want) {
			t.Errorf("%v: %v", tc.args, err)
		}
	}
	err := Command(context.Background(), "accounts", []string{"-control-secret", secret, "-keys", dir}, io.Discard)
	if err == nil || !errors.Is(err, errNoCalls) {
		t.Errorf("accounts with keys: %v", err)
	}
}
