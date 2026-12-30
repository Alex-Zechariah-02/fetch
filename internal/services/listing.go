// Pages of orders, newest placed first: the list is walked backwards from
// the cursor, so a page costs the orders it passes, with no copy or sort of
// the whole list.

package services

import (
	"net/http"
	"slices"
	"time"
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

// page answers the order lists: /orders and the reports' list hold every
// order, a customer's list their own and a merchant's board its shop's;
// the reports list adds the page epoch, so a report can refuse pages that
// span a reset, retention or a cancellation.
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
	// The gateway decides the roles, including temporary grants.
	if path == "/orders" && subject == "" {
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
	response := paged("items", items, n, func(order Order) string { return order.ID })
	if path == internalOrders {
		response["epoch"] = d.pageEpoch
	}
	return result{status: http.StatusOK, body: response}
}

// Job is an order that waits for a rider, as every rider sees it: the area to drive to,
// and nothing that leads to the customer. It names each member, so one that Order gets
// later stays hidden here.
type Job struct {
	ID           string          `json:"id"`
	Merchant     string          `json:"merchant"`
	MerchantName string          `json:"merchant_name"`
	Items        []PricedLine    `json:"items"`
	Subtotal     int64           `json:"subtotal_sen"`
	DeliveryFee  int64           `json:"delivery_fee_sen"`
	Total        int64           `json:"total_sen"`
	Payment      string          `json:"payment"`
	Address      Area            `json:"address"`
	Status       string          `json:"status"`
	Rider        *string         `json:"rider"`
	Timeline     []TimelineEntry `json:"timeline"`
	CreatedAt    time.Time       `json:"created_at"`
}

// Area is the part of an address that a rider needs to choose a job.
type Area struct {
	Postcode string `json:"postcode"`
	City     string `json:"city"`
}

func jobOf(o *Order) Job {
	return Job{ID: o.ID, Merchant: o.Merchant, MerchantName: o.MerchantName, Items: o.Items, Subtotal: o.Subtotal, DeliveryFee: o.DeliveryFee,
		Total: o.Total, Payment: o.Payment, Address: Area{Postcode: o.Address.Postcode, City: o.Address.City}, Status: o.Status, Rider: o.Rider,
		Timeline: o.Timeline, CreatedAt: o.CreatedAt}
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
	available := []Job{}
	for i := start; i < len(d.list) && len(available) <= n; i++ {
		if d.list[i].Status == orderReady && d.list[i].Rider == nil {
			available = append(available, jobOf(&d.list[i]))
		}
	}
	response := paged("available", available, n, func(job Job) string { return job.ID })
	response["mine"] = d.carried(subject)
	return result{status: http.StatusOK, body: response}
}

// carried is every order rider has picked up and not yet delivered.
func (d *orders) carried(rider string) []Order {
	mine := []Order{}
	for _, order := range d.list {
		if order.Rider != nil && *order.Rider == rider && order.Status == orderPicked {
			mine = append(mine, order)
		}
	}
	return mine
}
