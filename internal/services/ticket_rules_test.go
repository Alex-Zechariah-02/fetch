// The ticket rules live in three places that must agree: the operation
// table's body schemas for support.create and support.reply, the Support
// handler's own checks and the OpenAPI contract. TestTicketRulesAgree sends
// every boundary body the schema names to a service with built-in
// protection and to one without it; TestTicketContractMatchesTheRules reads
// the contract text and compares its fields, bounds and required list with
// the schema.
// In TestTicketRulesAgree both modes store each accepted ticket.

package services

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// operationSchema returns the request body rule of operation id in the
// operation table.
func operationSchema(t *testing.T, id string) map[string]any {
	t.Helper()
	for _, op := range Operations() {
		if op.ID == id {
			return op.Schema
		}
	}
	t.Fatalf("the operation table has no %s", id)
	return nil
}

// ticketCase is one create-ticket body, the customer that sends it, and
// whether the schema refuses it.
type ticketCase struct {
	name, body, customer string
	refuse               bool
}

func TestTicketRulesAgree(t *testing.T) {
	t.Parallel()
	stack := newProtectedStack(t)
	server := httptest.NewServer(stack.orders)
	t.Cleanup(server.Close)
	key := map[string][]byte{"support": stack.secrets.caller("support")}
	open := newService(t, Config{Name: "support", Keys: key, OrdersURL: server.URL})
	guarded := newService(t, Config{Name: "support", Keys: key, OrdersURL: server.URL, Protection: stack.dir})
	schema := operationSchema(t, "support.create")
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatal("the support.create schema declares no properties")
	}
	required, ok := schema["required"].([]string)
	if !ok {
		t.Fatal("the support.create schema declares no required list")
	}
	data, ok := stack.orders.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", stack.orders.data)
	}
	valid := map[string]string{"subject": "A valid subject", "message": "A valid message."}
	var cases []ticketCase
	serial := 0
	// Each case's customer is its own, so the operation's rate limit, which
	// counts per account, refuses no case.
	add := func(name string, members map[string]string, refuse bool) string {
		serial++
		body, err := json.Marshal(members)
		if err != nil {
			t.Fatal(err)
		}
		customer := fmt.Sprintf("cust-t%02d", serial)
		cases = append(cases, ticketCase{name, string(body), customer, refuse})
		return customer
	}
	for _, field := range slices.Sorted(maps.Keys(properties)) {
		rule, ok := properties[field].(map[string]any)
		low, hasLow := rule["minLength"].(int)
		high, hasHigh := rule["maxLength"].(int)
		if !ok || !hasLow || !hasHigh {
			t.Fatalf("the support.create schema's %s declares no string length bounds", field)
		}
		for _, n := range []int{low - 1, low, high, high + 1} {
			if n < 0 {
				continue
			}
			members := maps.Clone(valid)
			value := strings.Repeat("x", n)
			// An order's form is fixed, so only its length differs.
			if field == "order" && n > len(orderPrefix) {
				value = orderPrefix + strings.Repeat("0", n-len(orderPrefix))
			}
			members[field] = value
			refuse := n < low || n > high
			customer := add(fmt.Sprintf("%s of %d characters", field, n), members, refuse)
			if field == "order" && !refuse {
				data.locked(func() {
					data.list = append(data.list, Order{ID: value, Customer: customer, Status: "placed"})
					data.index[value] = len(data.list) - 1
				})
			}
		}
	}
	for _, member := range required {
		members := maps.Clone(valid)
		delete(members, member)
		add("without "+member, members, true)
	}
	members := maps.Clone(valid)
	members["extra"] = "member"
	add("an unknown member", members, schema["additionalProperties"] == false)
	now := time.Now().Unix()
	for _, tc := range cases {
		token := sign(t, stack.key, "fetch-test-a", map[string]any{
			"iss": "fetch-accounts", "aud": "fetch-gateway", "sub": tc.customer,
			"roles": []string{"CUSTOMER"}, "nbf": now, "exp": now + 600,
		}, nil)
		replies := map[string]*httptest.ResponseRecorder{
			"with built-in protection":    call(guarded, http.MethodPost, "/support/tickets", tc.body, token),
			"without built-in protection": serviceRequest(open, fixture{method: http.MethodPost, path: "/support/tickets", body: tc.body, subject: tc.customer, roles: "CUSTOMER"}),
		}
		for mode, w := range replies {
			want := http.StatusCreated
			if tc.refuse {
				want = http.StatusBadRequest
			}
			if w.Code != want {
				t.Errorf("%s %s: %d %s", tc.name, mode, w.Code, w.Body)
			}
		}
	}
}

// ticketField finds one property of a contract body schema, ticketBound a
// minLength or maxLength inside it, ticketRequired one required member.
var (
	ticketField    = regexp.MustCompile(`(?m)^ {16}([a-z_]+):$`)
	ticketBound    = regexp.MustCompile(`(?m)^ +(minLength|maxLength): ([0-9]+)$`)
	ticketRequired = regexp.MustCompile(`(?m)^ {16}- ([a-z_]+)$`)
)

// contractSchema returns the request body's property blocks of POST path in
// the support contract, by field name, and its required list, sorted.
func contractSchema(t *testing.T, path string) (map[string]string, []string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "openapi", "support.openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	_, block, found := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n  "+path+":\n    post:\n")
	if !found {
		t.Fatalf("%s: the support contract declares no POST", path)
	}
	_, block, found = strings.Cut(block, "      requestBody:\n")
	if !found {
		t.Fatalf("%s: the contract's POST declares no request body", path)
	}
	block = block[:sectionEnd(block, 6)]
	_, block, found = strings.Cut(block, "            schema:\n")
	if !found {
		t.Fatalf("%s: the contract's request body declares no schema", path)
	}
	block = block[:sectionEnd(block, 12)]
	_, properties, found := strings.Cut(block, "              properties:\n")
	if !found {
		t.Fatalf("%s: the contract schema declares no properties", path)
	}
	properties = properties[:sectionEnd(properties, 15)]
	fields := map[string]string{}
	matches := ticketField.FindAllStringSubmatchIndex(properties, -1)
	for i, match := range matches {
		end := len(properties)
		if i+1 < len(matches) {
			end = matches[i+1][0]
		}
		fields[properties[match[2]:match[3]]] = properties[match[0]:end]
	}
	_, list, found := strings.Cut(block, "              required:\n")
	if !found {
		t.Fatalf("%s: the contract schema declares no required list", path)
	}
	list = list[:sectionEnd(list, 15)]
	var required []string
	for _, match := range ticketRequired.FindAllStringSubmatch(list, -1) {
		required = append(required, match[1])
	}
	slices.Sort(required)
	return fields, required
}

func TestTicketContractMatchesTheRules(t *testing.T) {
	t.Parallel()
	for _, operation := range []struct{ id, path string }{
		{"support.create", "/support/tickets"},
		{"support.reply", "/support/reply/{rest}"},
	} {
		fields, required := contractSchema(t, operation.path)
		schema := operationSchema(t, operation.id)
		properties, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("the %s schema declares no properties", operation.id)
		}
		declared, want := slices.Sorted(maps.Keys(fields)), slices.Sorted(maps.Keys(properties))
		if !slices.Equal(declared, want) {
			t.Errorf("%s: the contract's fields %v are not the schema's %v", operation.path, declared, want)
		}
		if want, ok = schema["required"].([]string); !ok {
			t.Fatalf("the %s schema declares no required list", operation.id)
		}
		if !slices.Equal(required, slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: the contract requires %v, the schema %v", operation.path, required, want)
		}
		for field, block := range fields {
			rules, ok := properties[field].(map[string]any)
			if !ok {
				continue
			}
			bounds := map[string]int{}
			for _, match := range ticketBound.FindAllStringSubmatch(block, -1) {
				n, err := strconv.Atoi(match[2])
				if err != nil {
					t.Fatalf("%s: %s is not a number", operation.path, match[0])
				}
				bounds[match[1]] = n
			}
			for _, name := range []string{"minLength", "maxLength"} {
				limit, has := rules[name].(int)
				got, found := bounds[name]
				if !has || !found || got != limit {
					t.Errorf("%s: the contract's %s for %s reads %d, the schema's is %d", operation.path, name, field, got, limit)
				}
			}
		}
	}
}
