// The ticket rules live in three places that must agree: the operation
// table's body schemas for support.create and support.reply, the Support
// handler's own checks and the OpenAPI contract. TestTicketRulesAgree sends
// every boundary body the schema names to a service with built-in
// protection and to one without it; TestTicketContractMatchesTheRules reads
// the contract and compares its fields, bounds and required list with
// the schema.
// In TestTicketRulesAgree both modes store each accepted ticket.

package services

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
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

func TestTicketContractMatchesTheRules(t *testing.T) {
	t.Parallel()
	for _, operation := range []struct{ id, path string }{
		{"support.create", "/support/tickets"},
		{"support.reply", "/support/reply/{rest}"},
	} {
		body := readBody(t, "support", "post", operation.path)
		schema := operationSchema(t, operation.id)
		properties, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("the %s schema declares no properties", operation.id)
		}
		declared, want := slices.Sorted(maps.Keys(body.Properties)), slices.Sorted(maps.Keys(properties))
		if !slices.Equal(declared, want) {
			t.Errorf("%s: the contract's fields %v are not the schema's %v", operation.path, declared, want)
		}
		if want, ok = schema["required"].([]string); !ok {
			t.Fatalf("the %s schema declares no required list", operation.id)
		}
		if required := slices.Sorted(slices.Values(body.Required)); !slices.Equal(required, slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: the contract requires %v, the schema %v", operation.path, required, want)
		}
		for field, declared := range body.Properties {
			rules, ok := properties[field].(map[string]any)
			if !ok {
				continue
			}
			for name, got := range map[string]*int{"minLength": declared.MinLength, "maxLength": declared.MaxLength} {
				limit, has := rules[name].(int)
				if !has || got == nil || *got != limit {
					t.Errorf("%s: the contract's %s for %s is not the schema's %d", operation.path, name, field, limit)
				}
			}
		}
	}
}
