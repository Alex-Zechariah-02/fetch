// Every Fetch API operation with the roles that may call it, its rate and its
// request body rule: each API's own table for built-in protection, and the
// source of the demonstration's baseline gateway policy (contract sections 4
// and 6), so both modes start from the same rules.

package services

import (
	"slices"
	"strings"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

// roles are the five roles Accounts issues; any other role in a token is
// ignored.
var roles = []string{"CUSTOMER", "MERCHANT", "RIDER", "SUPPORT", "OPERATIONS"}

// Roles returns a copy of the five roles Accounts issues.
func Roles() []string { return slices.Clone(roles) }

// window is every operation's rate window.
const window = 60 * time.Second

// Request body caps, shared by each handler and the operation table (so the
// policy and the service agree): each fits its schema's fields at their
// maxima in UTF-8, up to four bytes per code point. maxBody, the largest,
// bounds every read and is the demo gateway's max_body_bytes.
const (
	stockBody  = 256
	itemBody   = 512
	loginBody  = 3 << 10
	orderBody  = 4096
	ticketBody = 16 << 10
	maxBody    = ticketBody
)

func stringSchema(minimum, maximum int) map[string]any {
	return map[string]any{"type": "string", "minLength": minimum, "maxLength": maximum}
}
func integerSchema(minimum, maximum int) map[string]any {
	return map[string]any{"type": "integer", "minimum": minimum, "maximum": maximum}
}
func objectSchema(required []string, properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "required": required, "properties": properties}
}

// Operations lists every API operation in the baseline policy's order.
func Operations() []guard.Operation {
	// Each field's bound is the OpenAPI schema's; the guard refuses a body outside it.
	itemChange := objectSchema([]string{}, map[string]any{"price_sen": integerSchema(minPrice, maxPrice), "available": map[string]any{"type": "boolean"}})
	stockChange := objectSchema([]string{"delta"}, map[string]any{"delta": integerSchema(-maxDelta, maxDelta)})
	line := objectSchema([]string{"item", "quantity"}, map[string]any{"item": stringSchema(idLen, idLen), "quantity": integerSchema(1, maxQuantity)})
	address := objectSchema([]string{"line1", "postcode", "city", "state"}, map[string]any{
		"line1": stringSchema(1, maxLine), "line2": stringSchema(0, maxLine), "postcode": stringSchema(postcodeLen, postcodeLen), "city": stringSchema(1, maxCity),
		"state": map[string]any{"type": "string", "enum": slices.Clone(states)},
	})
	checkout := objectSchema([]string{"merchant", "items", "address", "payment"}, map[string]any{
		"merchant": stringSchema(idLen, idLen), "items": map[string]any{"type": "array", "items": line, "minItems": 1, "maxItems": maxItems},
		"address": address, "note": stringSchema(0, maxNote), "payment": map[string]any{"type": "string", "enum": []string{"cash", "wallet"}},
	})
	ticket := objectSchema([]string{"subject", "message"}, map[string]any{"subject": stringSchema(minSubject, maxSubject), "message": stringSchema(1, maxMessage), "order": stringSchema(minOrder, maxOrder), "request_ref": stringSchema(minRef, maxRef)})
	reply := objectSchema([]string{"message"}, map[string]any{"message": stringSchema(1, maxMessage)})
	login := objectSchema([]string{"email", "password"}, map[string]any{"email": stringSchema(minEmail, maxEmail), "password": stringSchema(1, maxPassword)})
	public, all := []string(nil), roles
	customer, merchant, rider := []string{"CUSTOMER"}, []string{"MERCHANT"}, []string{"RIDER"}
	support, operations := []string{"SUPPORT"}, []string{"OPERATIONS"}
	op := func(id, api, method, target string, roles []string, count, maxBytes int, schema map[string]any) guard.Operation {
		return guard.Operation{ID: id, API: api, Method: method, Target: target, Roles: slices.Clone(roles), Count: count, Window: window, MaxBytes: maxBytes, Schema: schema}
	}
	// A count is the requests the guard admits per key and window; past it the answer is 429.
	return []guard.Operation{
		op("inventory.categories", "inventory", "GET", "/inventory/categories", public, 120, 0, nil),
		op("inventory.merchants", "inventory", "GET", "/inventory/merchants", public, 120, 0, nil),
		op("inventory.merchant", "inventory", "GET", "/inventory/merchants/*", public, 120, 0, nil),
		op("inventory.search", "inventory", "GET", "/inventory/search", public, 60, 0, nil),
		op("inventory.item", "inventory", "GET", "/inventory/items/*", public, 120, 0, nil),
		op("inventory.item.update", "inventory", "PATCH", "/inventory/items/*", merchant, 30, itemBody, itemChange),
		op("inventory.stock.read", "inventory", "GET", "/inventory/stock/*", []string{"MERCHANT", "OPERATIONS"}, 100, 0, nil),
		op("inventory.stock.adjust", "inventory", "PATCH", "/inventory/stock/*", []string{"MERCHANT", "OPERATIONS"}, 30, stockBody, stockChange),
		op("orders.quote", "orders", "GET", "/orders/quote", customer, 60, 0, nil),
		op("orders.create", "orders", "POST", "/orders", customer, 10, orderBody, checkout),
		op("orders.mine", "orders", "GET", "/orders/mine", customer, 60, 0, nil),
		op("orders.wallet", "orders", "GET", "/orders/wallet", customer, 60, 0, nil),
		op("orders.detail", "orders", "GET", "/orders/detail/*", all, 120, 0, nil),
		op("orders.cancel", "orders", "POST", "/orders/cancel/*", customer, 10, 0, nil),
		op("orders.merchant", "orders", "GET", "/orders/merchant", merchant, 120, 0, nil),
		op("orders.accept", "orders", "POST", "/orders/accept/*", merchant, 60, 0, nil),
		op("orders.ready", "orders", "POST", "/orders/ready/*", merchant, 60, 0, nil),
		op("orders.jobs", "orders", "GET", "/orders/jobs", rider, 120, 0, nil),
		op("orders.pickup", "orders", "POST", "/orders/pickup/*", rider, 60, 0, nil),
		op("orders.deliver", "orders", "POST", "/orders/deliver/*", rider, 60, 0, nil),
		op("orders.all", "orders", "GET", "/orders", []string{"SUPPORT", "OPERATIONS"}, 60, 0, nil),
		op("reports.merchant", "reports", "GET", "/reports/merchant", merchant, 30, 0, nil),
		op("reports.summary", "reports", "GET", "/reports/summary", operations, 30, 0, nil),
		op("reports.sales", "reports", "GET", "/reports/sales", operations, 30, 0, nil),
		op("reports.top-items", "reports", "GET", "/reports/top-items", operations, 30, 0, nil),
		op("support.create", "support", "POST", "/support/tickets", customer, 5, ticketBody, ticket),
		op("support.mine", "support", "GET", "/support/mine", customer, 60, 0, nil),
		op("support.queue", "support", "GET", "/support/queue", support, 60, 0, nil),
		op("support.ticket", "support", "GET", "/support/ticket/*", []string{"CUSTOMER", "SUPPORT"}, 60, 0, nil),
		op("support.reply", "support", "POST", "/support/reply/*", []string{"CUSTOMER", "SUPPORT"}, 20, ticketBody, reply),
		op("support.resolve", "support", "POST", "/support/resolve/*", support, 20, 0, nil),
		op("accounts.login", "accounts", "POST", "/accounts/login", public, 10, loginBody, login),
		op("accounts.refresh", "accounts", "POST", "/accounts/refresh", all, 30, 0, nil),
		op("accounts.me", "accounts", "GET", "/accounts/me", all, 60, 0, nil),
	}
}

// operationsOf is the table of one API.
func operationsOf(api string) []guard.Operation {
	var table []guard.Operation
	for _, op := range Operations() {
		if op.API == api {
			table = append(table, op)
		}
	}
	return table
}

// routes is every API's operation table, by API, read once. A service
// answers only what its table names (and the /internal/ calls between
// services), so the table the guard and the gateway policy use is also the
// one that decides what a handler is reached for.
var routes = tablesOf(Operations())

func tablesOf(operations []guard.Operation) map[string][]guard.Operation {
	tables := map[string][]guard.Operation{}
	for _, op := range operations {
		tables[op.API] = append(tables[op.API], op)
	}
	return tables
}

// routed reports that api has an operation for method on path: a target
// ending in "/*" covers any longer path below it.
func routed(api, method, path string) bool {
	for _, op := range routes[api] {
		if op.Method != method {
			continue
		}
		prefix, wildcard := strings.CutSuffix(op.Target, "*")
		if path == op.Target || wildcard && len(path) > len(prefix) && strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// bodyLimit is the largest body any operation of api takes, and Inventory's
// internal reservation (a checkout's lines); no read goes past it.
func bodyLimit(api string) int64 {
	largest := 0
	if api == "inventory" {
		largest = orderBody
	}
	for _, op := range routes[api] {
		largest = max(largest, op.MaxBytes)
	}
	return int64(largest)
}
