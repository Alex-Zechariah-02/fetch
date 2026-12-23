// Client lists: the shop app keeps copies of the services' lists — sections,
// order and ticket statuses, payments, roles and homes, the demo accounts, a
// free-delivery reason, the idempotency key form and the search bounds. These
// tests read each copy from the client source and fail when it no longer
// agrees with the service's definition, so a changed list or bound cannot
// leave the browser and the service disagreeing.

package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// clientList reads the quoted values of the export const named name in
// lib/types.ts, with or without a type between the name and the list.
func clientList(t *testing.T, name string) []string {
	t.Helper()
	list := regexp.MustCompile(`export const ` + name + `[^=]*=\s*\[([^\]]*)\]`).FindStringSubmatch(clientSource(t, "lib/types.ts"))
	if list == nil {
		t.Fatalf("lib/types.ts: no %s list", name)
	}
	var values []string
	for _, quoted := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(list[1], -1) {
		values = append(values, quoted[1])
	}
	return values
}

// sameSet reports that a and b hold the same values, order and repeats aside.
func sameSet(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

// rolesPermitted returns the roles of the operation method and path route
// to, matched as routed decides.
func rolesPermitted(method, path string) ([]string, bool) {
	for _, op := range Operations() {
		prefix, wildcard := strings.CutSuffix(op.Target, "*")
		if op.Method == method && (path == op.Target || wildcard && len(path) > len(prefix) && strings.HasPrefix(path, prefix)) {
			return op.Roles, true
		}
	}
	return nil, false
}

func TestClientListsMatchTheServices(t *testing.T) {
	t.Parallel()
	var statuses, ended []string
	for _, row := range statusTable() {
		statuses = append(statuses, row.name)
		if !row.live {
			ended = append(ended, row.name)
		}
	}
	var roles, homes []string
	for _, user := range Users() {
		roles = append(roles, user.Roles...)
		homes = append(homes, user.Home)
	}
	shop := sections()
	for _, c := range []struct {
		name string
		want []string
	}{
		{"sections", shop[:]},
		{"orderStatuses", statuses},
		{"endedStatuses", ended},
		{"payments", payments()},
		{"freeReasons", []string{freeMart}},
		{"ticketStatuses", []string{ticketOpen, ticketAnswered, ticketResolved}},
		{"roles", roles},
		{"homes", homes},
	} {
		if got := clientList(t, c.name); !sameSet(got, c.want) {
			t.Errorf("client %s %q, the services' list is %q", c.name, got, c.want)
		}
	}
}

func TestClientHomesAreRoutes(t *testing.T) {
	t.Parallel()
	routes := clientSource(t, "app/app.tsx")
	for _, home := range clientList(t, "homes") {
		if !strings.Contains(routes, `path === '`+home+`'`) {
			t.Errorf("app/app.tsx: no route compares path with %q", home)
		}
	}
}

func TestClientKeyFormMatchesTheService(t *testing.T) {
	t.Parallel()
	found := regexp.MustCompile(`const keyForm = /(.+?)/`).FindStringSubmatch(clientSource(t, "lib/api.ts"))
	if found == nil {
		t.Fatal("lib/api.ts: no keyForm pattern")
	}
	form, err := regexp.Compile(found[1])
	if err != nil {
		t.Fatalf("lib/api.ts keyForm: %v", err)
	}
	pad := strings.Repeat("a", 15)
	for _, key := range []string{pad, pad + "a", pad + strings.Repeat("a", 49), pad + strings.Repeat("a", 50), pad + "_", pad + "-", pad + ".", pad + " ", pad + "é", ""} {
		if got := form.MatchString(key); got != idempotencyKey(key) {
			t.Errorf("key %q: the client form says %t, the service says %t", key, got, !got)
		}
	}
}

func TestClientSearchBoundsMatchTheService(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		want int
	}{
		{"searchMin", minQuery},
		{"searchMax", maxQuery},
	} {
		if got := clientNumber(t, "lib/endpoints.ts", field(c.name)); got != c.want {
			t.Errorf("lib/endpoints.ts %s = %d, the service's bound is %d", c.name, got, c.want)
		}
	}
}

func TestClientAccountsAreInTheSeed(t *testing.T) {
	t.Parallel()
	rows := regexp.MustCompile(`\{\s*name: '([^']+)', email: '([^']+)', roles: \[([^\]]+)\](?:, note: '([^']+)')?`).FindAllStringSubmatch(clientSource(t, "account/signin.tsx"), -1)
	if len(rows) == 0 {
		t.Fatal("account/signin.tsx: no demoAccounts rows")
	}
	seeded := seedOrders()
	for _, row := range rows {
		name, email, note := row[1], row[2], row[4]
		var roles []string
		for _, quoted := range regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(row[3], -1) {
			roles = append(roles, quoted[1])
		}
		var user User
		found := false
		for _, candidate := range Users() {
			if candidate.Name == name && candidate.Email == email && sameSet(candidate.Roles, roles) {
				user, found = candidate, true
			}
		}
		if !found {
			t.Errorf("no seed user is %s <%s> with roles %q", name, email, roles)
			continue
		}
		// The note says what the account is for: a merchant's shop, a new
		// mart customer's free first order, or nothing for the other roles.
		want := ""
		switch {
		case slices.Contains(roles, "MERCHANT"):
			if user.Merchant == nil {
				t.Errorf("%s: a MERCHANT row's seed user has no merchant", email)
				continue
			}
			for _, merchant := range seedMerchants() {
				if merchant.ID == *user.Merchant {
					want = merchant.Name
				}
			}
			if want == "" {
				t.Errorf("%s: no seed merchant is %s", email, *user.Merchant)
				continue
			}
		case slices.Contains(roles, "CUSTOMER"):
			fresh := true
			for _, order := range seeded {
				if order.Customer == user.ID && martOrder(order) {
					fresh = false
				}
			}
			if fresh {
				want = "First Mart order is free"
			}
		}
		if note != want {
			t.Errorf("%s: note = %q, want %q", email, note, want)
		}
	}
}

func TestLabRolesMatchTheOperations(t *testing.T) {
	t.Parallel()
	role := regexp.MustCompile(`needs\(\s*'([A-Z]+)'`)
	call := regexp.MustCompile(`method: '([A-Z]+)',\s*path: '([^']+)'`)
	attacks := 0
	merchant := false
	for _, attack := range strings.Split(clientSource(t, "lab/attacks.tsx"), "\n        id: '")[1:] {
		named := role.FindStringSubmatch(attack)
		if named == nil {
			continue
		}
		attacks++
		merchant = merchant || named[1] == "MERCHANT"
		sent := call.FindStringSubmatch(attack)
		if sent == nil {
			t.Errorf("a lab attack needs %s but names no request", named[1])
			continue
		}
		permitted, found := rolesPermitted(sent[1], sent[2])
		if !found {
			t.Errorf("%s %s: no operation routes it", sent[1], sent[2])
			continue
		}
		if !sameSet(permitted, []string{named[1]}) {
			t.Errorf("%s %s permits %q; the lab attack needs exactly %s", sent[1], sent[2], permitted, named[1])
		}
	}
	if attacks < 6 {
		t.Errorf("only %d lab attacks name a role; the check wants at least six", attacks)
	}
	if !merchant {
		t.Error("no lab attack names the role MERCHANT")
	}
}

func TestClientFindsTheRefusedLine(t *testing.T) {
	t.Parallel()
	found := regexp.MustCompile(`answer\.field \? /(.+?)/\.exec`).FindStringSubmatch(clientSource(t, "orders/checkout.tsx"))
	if found == nil {
		t.Fatal("orders/checkout.tsx: no refused-line pattern")
	}
	line := regexp.MustCompile(found[1])
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	r := httptest.NewRequest(http.MethodPost, "/internal/reservations", strings.NewReader(`{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1},{"item":"ITM-999","quantity":1}]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Service-Key", string(secrets.caller("orders")))
	r.Header.Set("Idempotency-Key", "refused-line-check-01")
	r.Header.Set(ownerHeader, testOwner)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var answer struct {
		Field string `json:"field"`
	}
	if w.Code != http.StatusUnprocessableEntity || json.Unmarshal(w.Body.Bytes(), &answer) != nil {
		t.Fatalf("reservation: %d %s", w.Code, w.Body)
	}
	index := line.FindStringSubmatch(answer.Field)
	if len(index) != 2 || index[1] != "1" {
		t.Errorf("the client reads the refused line from field %q as %v, not index 1", answer.Field, index)
	}
}

func TestSectionsMatchTheContract(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "openapi", "inventory.openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	yaml := strings.ReplaceAll(string(data), "\r\n", "\n")
	enums := regexp.MustCompile(`enum:\n((?: +- \S+\n)+)`).FindAllStringSubmatch(yaml, -1)
	if len(enums) == 0 {
		t.Fatal("inventory.openapi.yaml: no enum lists")
	}
	for _, enum := range enums {
		var values []string
		for _, item := range regexp.MustCompile(`(?m)- (\S+)`).FindAllStringSubmatch(enum[1], -1) {
			values = append(values, item[1])
		}
		if want := sections(); !sameSet(values, want[:]) {
			t.Errorf("contract enum %q, the service's sections are %q", values, want)
		}
	}
}
