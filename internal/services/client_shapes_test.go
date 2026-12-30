// Client shapes: lib/types.ts declares by hand the shapes the shop app reads.
// These tests parse those interfaces and hold real service answers against
// them: every member, its JSON kind and whether it may be null or absent. A
// member that a service renames, retypes, adds or drops fails here.

package services

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// shape is one TypeScript type: a JSON kind, the element of an array or the
// members of an object, and whether null is allowed.
type shape struct {
	kind     string
	null     bool
	optional bool
	elem     *shape
	members  map[string]shape
}

// declarations holds the client's interfaces as tokens, and its other type
// names, each of which is a list of strings.
type declarations struct {
	interfaces map[string][]string
	strings    map[string]bool
}

var typeToken = regexp.MustCompile(`'[^']*'|\w+|\[\]|[{}()<>|?:\[\]]`)

func readDeclarations(t *testing.T) declarations {
	t.Helper()
	source := regexp.MustCompile(`(?m)//.*$`).ReplaceAllString(clientSource(t, "lib/types.ts"), "")
	found := declarations{map[string][]string{}, map[string]bool{}}
	for _, alias := range regexp.MustCompile(`(?m)^export type (\w+) = (?:\(typeof \w+\)\[number\]|'[^\n]*')$`).FindAllStringSubmatch(source, -1) {
		found.strings[alias[1]] = true
	}
	for _, block := range regexp.MustCompile(`(?ms)^export interface (\w+(?:<T>)?) (\{[^\n]+\}$|\{\n.*?^\}$)`).FindAllStringSubmatch(source, -1) {
		found.interfaces[strings.TrimSuffix(block[1], "<T>")] = typeToken.FindAllString(block[2], -1)
	}
	if len(found.interfaces) != strings.Count(source, "export interface ") {
		t.Fatalf("lib/types.ts: read %d of %d interfaces", len(found.interfaces), strings.Count(source, "export interface "))
	}
	return found
}

// parse reads one type from the front of tokens and returns the rest.
func (d declarations) parse(tokens []string) (shape, []string, error) {
	read, rest, err := d.single(tokens)
	for err == nil && len(rest) > 0 && (rest[0] == "[]" || rest[0] == "|") {
		if rest[0] == "[]" {
			element := read
			read, rest = shape{kind: "array", elem: &element}, rest[1:]
			continue
		}
		var other shape
		other, rest, err = d.single(rest[1:])
		if err == nil && other.kind != "null" && other.kind != read.kind {
			err = fmt.Errorf("a union of %s and %s", read.kind, other.kind)
		}
		read.null = read.null || other.kind == "null"
	}
	return read, rest, err
}

func (d declarations) single(tokens []string) (shape, []string, error) {
	if len(tokens) == 0 {
		return shape{}, nil, fmt.Errorf("a type is missing")
	}
	first, rest := tokens[0], tokens[1:]
	switch {
	case first == "{":
		return d.object(rest)
	case first == "string" || first == "number" || first == "boolean" || first == "null":
		return shape{kind: first}, rest, nil
	case first[0] == '\'' || d.strings[first]:
		return shape{kind: "string"}, rest, nil
	case first == "(" && len(rest) > 5 && rest[0] == "typeof":
		// (typeof homes)[number]: one value of a list of strings.
		return shape{kind: "string"}, rest[6:], nil
	case d.interfaces[first] == nil:
		return shape{}, nil, fmt.Errorf("unknown type %s", first)
	}
	body := slices.Clone(d.interfaces[first])
	if len(rest) > 2 && rest[0] == "<" {
		for i, token := range body {
			if token == "T" {
				body[i] = rest[1]
			}
		}
		rest = rest[3:]
	}
	read, _, err := d.parse(body)
	return read, rest, err
}

func (d declarations) object(tokens []string) (shape, []string, error) {
	read := shape{kind: "object", members: map[string]shape{}}
	for len(tokens) > 3 && tokens[0] != "}" {
		name, optional := tokens[0], tokens[1] == "?"
		tokens = tokens[1:]
		if optional {
			tokens = tokens[1:]
		}
		member, rest, err := d.parse(tokens[1:])
		if err != nil {
			return shape{}, nil, fmt.Errorf("%s: %w", name, err)
		}
		member.optional = optional
		read.members[name], tokens = member, rest
	}
	if len(tokens) == 0 || tokens[0] != "}" {
		return shape{}, nil, fmt.Errorf("an object does not end")
	}
	return read, tokens[1:], nil
}

// differences lists where value, a decoded answer, is not of the shape want.
func differences(at string, value any, want shape) []string {
	kind := "null"
	var found []string
	switch value := value.(type) {
	case string:
		kind = "string"
	case float64:
		kind = "number"
	case bool:
		kind = "boolean"
	case []any:
		kind = "array"
		if want.kind != kind {
			break
		}
		if len(value) == 0 {
			found = append(found, at+" is empty, so the answer shows no element")
		}
		for _, element := range value {
			found = append(found, differences(at+"[]", element, *want.elem)...)
		}
	case map[string]any:
		kind = "object"
		if want.kind != kind {
			break
		}
		for _, name := range slices.Sorted(maps.Keys(value)) {
			if _, known := want.members[name]; !known {
				found = append(found, at+"."+name+" is not in the client's type")
			}
		}
		for _, name := range slices.Sorted(maps.Keys(want.members)) {
			member, sent := value[name]
			if sent {
				found = append(found, differences(at+"."+name, member, want.members[name])...)
			} else if !want.members[name].optional {
				found = append(found, at+"."+name+" is not in the answer")
			}
		}
	}
	if kind != want.kind && (kind != "null" || !want.null) {
		found = append(found, fmt.Sprintf("%s is %s, the client's type says %s", at, kind, want.kind))
	}
	return slices.Compact(found)
}

// seededAPIs are the five APIs over the seed, by name.
func seededAPIs(t *testing.T) map[string]*Service {
	t.Helper()
	inventory, orders := newCommerce(t)
	support := supportWith(t, orders)
	server := httptest.NewServer(orders)
	t.Cleanup(server.Close)
	reports := newService(t, Config{Name: "reports", Keys: reportsKeys(orders), OrdersURL: server.URL})
	// The rider's board then has one job to take and one being carried.
	for _, step := range []fixture{
		{method: "POST", path: "/orders/pickup/ORD-1004", subject: "rider-01", roles: "RIDER"},
		{method: "POST", path: "/orders/ready/ORD-1003", subject: "merchant-002", roles: "MERCHANT"},
	} {
		if w := serviceRequest(orders, step); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step.path, w.Code, w.Body)
		}
	}
	// The seeded ticket names an order and no request; this one is the reverse.
	filed := serviceRequest(support, fixture{method: "POST", path: "/support/tickets", body: `{"subject":"App problem","message":"It failed.","request_ref":"0123456789abcdef"}`, subject: "cust-001", roles: "CUSTOMER"})
	if filed.Code != http.StatusCreated {
		t.Fatalf("filing a ticket: %d %s", filed.Code, filed.Body)
	}
	return map[string]*Service{"inventory": inventory, "orders": orders, "support": support, "reports": reports, "accounts": newProtectedStack(t).accounts}
}

func TestClientShapesMatchTheAnswers(t *testing.T) {
	t.Parallel()
	apis := seededAPIs(t)
	inventory, orders, support, reports := apis["inventory"], apis["orders"], apis["support"], apis["reports"]
	get := func(s *Service, path, subject, roles string) *httptest.ResponseRecorder {
		return serviceRequest(s, fixture{method: "GET", path: path, subject: subject, roles: roles})
	}
	known := readDeclarations(t)
	for _, c := range []struct {
		name   string
		want   string
		answer *httptest.ResponseRecorder
	}{
		{"categories", "List<Category>", get(inventory, "/inventory/categories", "", "")},
		{"merchants", "List<Merchant>", get(inventory, "/inventory/merchants?limit=2", "", "")},
		{"merchant", "MerchantPage", get(inventory, "/inventory/merchants/MER-001", "", "")},
		{"search", "List<SearchHit>", get(inventory, "/inventory/search?q=nasi", "", "")},
		{"item", "ItemPage", get(inventory, "/inventory/items/ITM-501", "", "")},
		{"stock", "Stock", get(inventory, "/inventory/stock/ITM-501", "ops-01", "OPERATIONS")},
		{"every order", "List<Order>", get(orders, "/orders?limit=100", "ops-01", "OPERATIONS")},
		{"order", "{ order: Order }", get(orders, "/orders/detail/ORD-1001", "cust-001", "CUSTOMER")},
		{"wallet", "{ balance_sen: number }", get(orders, "/orders/wallet", "cust-001", "CUSTOMER")},
		{"quote with a fee", "Quote", get(orders, "/orders/quote?merchant=MER-001", "cust-003", "CUSTOMER")},
		{"free quote", "Quote", get(orders, "/orders/quote?merchant=MER-005", "cust-003", "CUSTOMER")},
		{"jobs", "Jobs", get(orders, "/orders/jobs", "rider-01", "RIDER")},
		{"queue", "List<TicketSummary>", get(support, "/support/queue", "support-01", "SUPPORT")},
		{"ticket", "{ ticket: Ticket }", get(support, "/support/ticket/TKT-1001", "cust-002", "CUSTOMER")},
		{"ticket without an order", "{ ticket: Ticket }", get(support, "/support/ticket/TKT-1002", "cust-001", "CUSTOMER")},
		{"merchant report", "MerchantReport", get(reports, "/reports/merchant?"+seedWindow(), "merchant-001", "MERCHANT")},
		{"summary", "Summary", get(reports, "/reports/summary?"+seedWindow(), "ops-01", "OPERATIONS")},
		{"sales", "Sales", get(reports, "/reports/sales?"+seedWindow(), "ops-01", "OPERATIONS")},
		{"top items", "TopItems", get(reports, "/reports/top-items?"+seedWindow(), "ops-01", "OPERATIONS")},
		{"customer sign-in", "SignedIn", call(apis["accounts"], "POST", "/accounts/login", `{"email":"customer1@fetch.test","password":"FetchDemo2026!"}`, "")},
		{"merchant sign-in", "SignedIn", call(apis["accounts"], "POST", "/accounts/login", `{"email":"merchant1@fetch.test","password":"FetchDemo2026!"}`, "")},
	} {
		want, _, err := known.parse(typeToken.FindAllString(c.want, -1))
		if err != nil {
			t.Fatalf("lib/types.ts %s: %v", c.want, err)
		}
		var value any
		if c.answer.Code != http.StatusOK || json.Unmarshal(c.answer.Body.Bytes(), &value) != nil {
			t.Errorf("%s: %d %s", c.name, c.answer.Code, c.answer.Body)
			continue
		}
		for _, difference := range differences(c.name, value, want) {
			t.Error(difference)
		}
	}
}
