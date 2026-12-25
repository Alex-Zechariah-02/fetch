// Ticket lists and order references of the Support API: the lists page,
// newest first, and give each ticket's summary (its last message cut to a
// preview); a ticket's messages come only from its own page.

package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"time"
	"unicode/utf8"
)

// previewRunes bounds a summary's preview of the last message.
const previewRunes = 120

// TicketSummary is a ticket in a list: no messages, their count and a
// preview of the last one.
type TicketSummary struct {
	ID           string    `json:"id"`
	Customer     string    `json:"customer"`
	CustomerName string    `json:"customer_name"`
	Order        *string   `json:"order"`
	RequestRef   *string   `json:"request_ref"`
	Subject      string    `json:"subject"`
	Status       string    `json:"status"`
	MessageCount int       `json:"message_count"`
	Preview      string    `json:"preview"`
	UpdatedAt    time.Time `json:"updated_at"`
	CreatedAt    time.Time `json:"created_at"`
}

func summarise(ticket Ticket) TicketSummary {
	summary := TicketSummary{ID: ticket.ID, Customer: ticket.Customer, CustomerName: ticket.CustomerName, Order: ticket.Order, RequestRef: ticket.RequestRef, Subject: ticket.Subject, Status: ticket.Status, MessageCount: len(ticket.Messages), UpdatedAt: ticket.CreatedAt, CreatedAt: ticket.CreatedAt}
	if n := len(ticket.Messages); n > 0 {
		last := ticket.Messages[n-1]
		summary.Preview, summary.UpdatedAt = preview(last.Body), last.At
	}
	return summary
}

func preview(body string) string {
	if utf8.RuneCountInString(body) <= previewRunes {
		return body
	}
	return string([]rune(body)[:previewRunes]) + "…"
}

// list answers /support/mine (a customer's tickets) and /support/queue
// (every ticket, for support agents), a page at a time.
func (d *support) list(r *http.Request, subject string) result {
	q, ok := query(r, "status", "limit", "after")
	if !ok {
		return invalidQuery()
	}
	mine := r.URL.Path == "/support/mine"
	if mine {
		if q.Has("status") {
			return invalidQuery()
		}
		if !hasRole(r, "CUSTOMER") {
			return notFound()
		}
	} else if !hasRole(r, "SUPPORT") {
		return notFound()
	}
	status := q.Get("status")
	if status != "" && !ticketStatus(status) {
		return invalidQuery()
	}
	n, after, ok := pagination(q, boardPage)
	if !ok {
		return invalidQuery()
	}
	start := len(d.tickets) - 1
	if after != "" {
		position := slices.IndexFunc(d.tickets, func(t Ticket) bool { return t.ID == after })
		if position < 0 {
			return invalidQuery()
		}
		start = position - 1
	}
	// One ticket past the page shows whether another page follows.
	items := []TicketSummary{}
	for i := start; i >= 0 && len(items) <= n; i-- {
		ticket := d.tickets[i]
		if mine && ticket.Customer != subject || status != "" && ticket.Status != status {
			continue
		}
		items = append(items, summarise(ticket))
	}
	response := paged("items", items, n, func(summary TicketSummary) string { return summary.ID })
	return result{status: http.StatusOK, body: response}
}

func (d *support) outsideCtx(ctx context.Context, call func(context.Context)) error {
	epoch := d.epoch
	d.outside(ctx, call)
	if d.epoch != epoch {
		return errReplaced
	}
	return nil
}

// ownOrder checks with Orders that order is one of subject's, and returns
// the refusal when it is not, or 503 when Orders cannot say (an error, a
// status other than 200 or 404, or a 200 naming no customer).
func (d *support) ownOrder(ctx context.Context, subject, order string) *result {
	var status int
	var body []byte
	var err error
	replaced := d.outsideCtx(ctx, func(ctx context.Context) {
		status, body, err = d.orders.call(ctx, "GET", orderPath+url.PathEscape(order), nil, "")
		if err != nil || status != http.StatusOK && status != http.StatusNotFound {
			d.faults.report("order", status, err)
		}
	})
	var answer struct {
		Order struct {
			Customer string `json:"customer"`
		} `json:"order"`
	}
	unavailable := failure(http.StatusServiceUnavailable, "orders_unavailable", "Orders could not confirm the order. Try again later.", "")
	// Another customer's order is refused like one that does not exist.
	notOwn := failure(http.StatusUnprocessableEntity, "invalid_order", "Choose one of your own orders.", "order")
	switch {
	case replaced != nil || err != nil:
		return &unavailable
	case status == http.StatusNotFound:
		return &notOwn
	case status != http.StatusOK:
		return &unavailable
	case json.Unmarshal(body, &answer) != nil || answer.Order.Customer == "":
		d.faults.report("order", status, nil)
		return &unavailable
	case answer.Order.Customer != subject:
		return &notOwn
	}
	return nil
}
