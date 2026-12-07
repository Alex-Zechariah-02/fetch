// Pages of orders, newest placed first: the list is walked backwards from
// the cursor, so a page costs the orders it passes, with no copy or sort of
// the whole list.

package services

import (
	"net/http"
	"slices"
)

// Page sizes: most lists default to 20; a merchant's board, a rider's jobs
// and the support lists, which a screen shows whole, to 50. No page is
// larger than 100. A rider carries at most maxCarried orders at once, which
// bounds the rider's own list.
const (
	defaultPage = 20
	boardPage   = 50
	maxPage     = 100
	maxCarried  = 20
)

// page answers the order lists: support and operations see every order, a
// customer their own, a merchant its shop's, and Reports reads every order
// with the page epoch, so a report can refuse pages that span a reset or retention.
func (d *orders) page(r *http.Request, path, subject string) result {
	q, ok := query(r, "status", "limit", "after")
	if !ok {
		return invalidQuery()
	}
	statuses := orderStatuses()
	if q.Get("status") != "" && !slices.Contains(statuses[:], q.Get("status")) {
		return invalidQuery()
	}
	size := defaultPage
	if path == "/orders/merchant" {
		size = boardPage
	}
	n, after, ok := pagination(q, size)
	if !ok {
		return invalidQuery()
	}
	if path == "/orders/mine" && !hasRole(r, "CUSTOMER") {
		return notFound()
	}
	if path == "/orders" && !hasRole(r, "SUPPORT") && !hasRole(r, "OPERATIONS") {
		return notFound()
	}
	var ownMerchant string
	if path == "/orders/merchant" {
		user, found := userByID(subject)
		if !found || !hasRole(r, "MERCHANT") || user.Merchant == nil {
			return notFound()
		}
		ownMerchant = *user.Merchant
	}
	if path == "/orders/mine" && q.Has("status") {
		return invalidQuery()
	}
	status := q.Get("status")
	listed := func(order Order) bool {
		return (path != "/orders/mine" || order.Customer == subject) && (ownMerchant == "" || order.Merchant == ownMerchant) && (status == "" || order.Status == status)
	}
	start := len(d.list) - 1
	if after != "" {
		position, found := d.index[after]
		if !found {
			return invalidQuery()
		}
		start = position - 1
	}
	// One order past the page shows whether another page follows.
	items := []Order{}
	for i := start; i >= 0 && len(items) <= n; i-- {
		if listed(d.list[i]) {
			items = append(items, d.list[i])
		}
	}
	response := map[string]any{"items": items[:min(n, len(items))]}
	if len(items) > n {
		response["next"] = items[n-1].ID
	}
	if path == "/internal/orders" {
		response["epoch"] = d.pageEpoch
	}
	return result{status: http.StatusOK, body: response}
}

// jobs is a rider's board: one page of ready, unassigned orders, oldest
// first so the longest-waiting job comes first, and every order the rider
// carries.
func (d *orders) jobs(r *http.Request, subject string) result {
	q, ok := query(r, "limit", "after")
	if !ok {
		return invalidQuery()
	}
	n, after, ok := pagination(q, boardPage)
	if !ok {
		return invalidQuery()
	}
	if !hasRole(r, "RIDER") {
		return notFound()
	}
	start := 0
	if after != "" {
		position, found := d.index[after]
		if !found {
			return invalidQuery()
		}
		start = position + 1
	}
	// One job past the page shows whether another page follows.
	available := []Order{}
	for i := start; i < len(d.list) && len(available) <= n; i++ {
		if d.list[i].Status == "ready" && d.list[i].Rider == nil {
			available = append(available, d.list[i])
		}
	}
	response := map[string]any{"available": available[:min(n, len(available))], "mine": d.carried(subject)}
	if len(available) > n {
		response["next"] = available[n-1].ID
	}
	return result{status: http.StatusOK, body: response}
}

// carried is every order rider has picked up and not yet delivered.
func (d *orders) carried(rider string) []Order {
	mine := []Order{}
	for _, order := range d.list {
		if order.Rider != nil && *order.Rider == rider && order.Status == "picked_up" {
			mine = append(mine, order)
		}
	}
	return mine
}
