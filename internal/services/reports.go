// The Reports API: summaries, sales by month, top items and a merchant's
// days, each computed from the current Orders API. A report reads every order
// a page at a time and keeps only the orders in its window, and refuses pages
// from two states of Orders (a reset, retention or a cancellation between pages):
// it then reads again.

package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

type reports struct {
	orders *serviceClient
	// outside runs the reads from Orders without the service lock.
	outside func(context.Context, func(context.Context))
	log     *slog.Logger
}

// Reports own no order data. Reset clears the service's receipts; every report
// reads the current Orders API rather than a separately seeded or stale copy.
func (d *reports) reset()        {}
func (d *reports) snapshot() any { return map[string]any{"source": "orders"} }
func (d *reports) close()        { d.orders.close() }

// errOrdersFailed is an Orders answer that is not a page: a defect, not an
// outage, answered 502.
var errOrdersFailed = errors.New("orders answered without a valid page")

// errOrdersChanged is a read whose pages came from two states of Orders.
var errOrdersChanged = errors.New("orders changed while the report read them")

const (
	maxReportOrders = 20000
	ordersTimeout   = 4 * time.Second
	// topItems is the published default page of the top-items report.
	topItems = 20
)

// load reads every order from Orders and keeps those keep accepts. When Orders
// changed between pages it reads again from the first, until ordersTimeout ends.
func (d *reports) load(ctx context.Context, keep func(Order) bool) ([]Order, error) {
	ctx, cancel := context.WithTimeout(ctx, ordersTimeout)
	defer cancel()
	for {
		kept, err := d.read(ctx, keep)
		if !errors.Is(err, errOrdersChanged) {
			return kept, err
		}
	}
}

// read is one read of every order, from one state of Orders.
func (d *reports) read(ctx context.Context, keep func(Order) bool) ([]Order, error) {
	kept := []Order{}
	after := ""
	seen := map[string]bool{}
	epoch := -1
	for read := 0; read < maxReportOrders; {
		path := fmt.Sprintf("%s?limit=%d", internalOrders, maxPage)
		if after != "" {
			path += "&after=" + url.QueryEscape(after)
		}
		status, body, err := d.orders.call(ctx, http.MethodGet, path, nil, "")
		if err != nil {
			return nil, err
		}
		if status >= http.StatusInternalServerError {
			return nil, fmt.Errorf("orders answered %d", status)
		}
		if status == http.StatusBadRequest && after != "" {
			return nil, errOrdersChanged // Orders no longer holds the order that after names
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("%w: status %d: %.200s", errOrdersFailed, status, body)
		}
		var page struct {
			Items []Order `json:"items"`
			Next  string  `json:"next"`
			Epoch *int    `json:"epoch"`
		}
		if json.Unmarshal(body, &page) != nil || page.Items == nil || page.Epoch == nil {
			return nil, fmt.Errorf("%w: invalid page", errOrdersFailed)
		}
		if epoch >= 0 && *page.Epoch != epoch {
			return nil, errOrdersChanged
		}
		epoch = *page.Epoch
		read += len(page.Items)
		for _, order := range page.Items {
			if keep(order) {
				kept = append(kept, order)
			}
		}
		if page.Next == "" {
			return kept, nil
		}
		if seen[page.Next] || len(page.Items) == 0 {
			return nil, fmt.Errorf("%w: cursor repeated", errOrdersFailed)
		}
		seen[page.Next] = true
		after = page.Next
	}
	return nil, errors.New("report source exceeds its bound")
}

type reportCount struct {
	Orders  int   `json:"orders"`
	Revenue int64 `json:"revenue_sen"`
}

func (d *reports) handle(r *http.Request, body []byte) result {
	if r.Method != http.MethodGet {
		return notFound()
	}
	if r.Header.Get(policy.SubjectHeader) == "" {
		return notFound()
	}
	q, ok := query(r, "from", "to", "limit")
	if !ok || r.URL.Path != "/reports/top-items" && q.Has("limit") {
		return invalidQuery()
	}
	to := time.Now().UTC().Truncate(24 * time.Hour)
	var err error
	if q.Has("to") {
		to, err = time.Parse(time.DateOnly, q.Get("to"))
		if err != nil {
			return invalidQuery()
		}
	}
	// Without from a report covers the 90 days ending at to, to included: a quarter.
	from := to.AddDate(0, 0, -89)
	if q.Has("from") {
		from, err = time.Parse(time.DateOnly, q.Get("from"))
		if err != nil {
			return invalidQuery()
		}
	}
	if from.After(to) {
		return invalidQuery()
	}
	limit, _, ok := pagination(q, topItems)
	if !ok {
		return invalidQuery()
	}
	merchantID := ""
	if r.URL.Path == "/reports/merchant" {
		user, found := userByID(r.Header.Get(policy.SubjectHeader))
		if !found || !hasRole(r, "MERCHANT") || user.Merchant == nil {
			return notFound()
		}
		merchantID = *user.Merchant
	}
	keep := func(order Order) bool {
		return order.Status != orderCancelled && !order.CreatedAt.Before(from) && order.CreatedAt.Before(to.AddDate(0, 0, 1)) && (merchantID == "" || order.Merchant == merchantID)
	}
	var selected []Order
	d.outside(r.Context(), func(ctx context.Context) { selected, err = d.load(ctx, keep) })
	if err != nil {
		// A caller that went away is not an Orders outage; the receipt says which.
		if r.Context().Err() != nil {
			return failure(499, "request_cancelled", "The caller cancelled the request before the report was ready.", "")
		}
		d.log.Error("report not computed", "path", r.URL.Path, "error", err)
		if errors.Is(err, errOrdersFailed) {
			return failure(http.StatusBadGateway, "orders_failed", "Orders answered the report wrongly. Try again later.", "")
		}
		return failure(http.StatusServiceUnavailable, "orders_unavailable", "Orders could not supply a complete report. Try again later.", "")
	}
	summary := reportCount{}
	customers, merchants := map[string]bool{}, map[string]bool{}
	for _, order := range selected {
		summary.Orders++
		summary.Revenue += order.Total
		customers[order.Customer] = true
		merchants[order.Merchant] = true
	}
	switch r.URL.Path {
	case "/reports/summary":
		average := int64(0)
		if summary.Orders > 0 {
			average = (summary.Revenue + int64(summary.Orders)/2) / int64(summary.Orders)
		}
		return result{status: http.StatusOK, body: map[string]any{"from": from.Format(time.DateOnly), "to": to.Format(time.DateOnly), "orders": summary.Orders, "revenue_sen": summary.Revenue, "customers": len(customers), "merchants": len(merchants), "average_order_sen": average}}
	case "/reports/merchant":
		type day struct {
			Date string `json:"date"`
			reportCount
		}
		days := map[string]day{}
		for _, order := range selected {
			date := order.CreatedAt.Format(time.DateOnly)
			entry, found := days[date]
			if !found {
				entry = day{Date: date}
			}
			entry.Orders++
			entry.Revenue += order.Total
			days[date] = entry
		}
		byDay := []day{}
		for _, date := range slices.Sorted(maps.Keys(days)) {
			byDay = append(byDay, days[date])
		}
		return result{status: http.StatusOK, body: map[string]any{"merchant": merchantID, "from": from.Format(time.DateOnly), "to": to.Format(time.DateOnly), "orders": summary.Orders, "revenue_sen": summary.Revenue, "by_day": byDay}}
	case "/reports/sales":
		type month struct {
			Month   string `json:"month"`
			Section string `json:"section"`
			reportCount
		}
		months := map[string]month{}
		sections := map[string]string{}
		for _, merchant := range seedMerchants() {
			sections[merchant.ID] = merchant.Section
		}
		for _, order := range selected {
			date := order.CreatedAt.Format("2006-01")
			section := sections[order.Merchant]
			key := date + ":" + section
			entry, found := months[key]
			if !found {
				entry = month{Month: date, Section: section}
			}
			entry.Orders++
			entry.Revenue += order.Total
			months[key] = entry
		}
		items := []month{}
		for _, key := range slices.Sorted(maps.Keys(months)) {
			items = append(items, months[key])
		}
		return result{status: http.StatusOK, body: map[string]any{"months": items}}
	case "/reports/top-items":
		type topItem struct {
			Item     string `json:"item"`
			Name     string `json:"name"`
			Merchant string `json:"merchant"`
			Quantity int    `json:"quantity"`
			Revenue  int64  `json:"revenue_sen"`
		}
		groups := map[string]*topItem{}
		for _, order := range selected {
			for _, line := range order.Items {
				if groups[line.Item] == nil {
					groups[line.Item] = &topItem{Item: line.Item, Name: line.Name, Merchant: order.Merchant}
				}
				groups[line.Item].Quantity += line.Quantity
				groups[line.Item].Revenue += int64(line.Quantity) * line.UnitPrice
			}
		}
		items := []topItem{}
		for _, item := range groups {
			items = append(items, *item)
		}
		slices.SortFunc(items, func(a, b topItem) int {
			if a.Quantity != b.Quantity {
				return b.Quantity - a.Quantity
			}
			return strings.Compare(a.Item, b.Item)
		})
		return result{status: http.StatusOK, body: map[string]any{"items": items[:min(limit, len(items))]}}
	}
	return notFound()
}
