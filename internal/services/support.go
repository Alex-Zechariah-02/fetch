// The Support API: customers open tickets and reply, support agents read
// the queue, answer and resolve. Tickets live in memory, at most
// keptTickets of them, each with at most maxMessages messages. A ticket's
// order reference is checked once, at creation: it must have the form of an
// order ID and be, by Orders' answer, one of the customer's own orders.

package services

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

type Message struct {
	From       string    `json:"from"`
	Author     string    `json:"author"`
	AuthorName string    `json:"author_name"`
	Body       string    `json:"body"`
	At         time.Time `json:"at"`
}
type Ticket struct {
	ID       string `json:"id"`
	Customer string `json:"customer"`
	// CustomerName is the customer's display name, so staff need not read
	// account IDs.
	CustomerName string    `json:"customer_name"`
	Order        *string   `json:"order"`
	RequestRef   *string   `json:"request_ref"`
	Subject      string    `json:"subject"`
	Status       string    `json:"status"`
	Messages     []Message `json:"messages"`
	CreatedAt    time.Time `json:"created_at"`
	// held counts the kept tickets of Customer, shared by all of them.
	held *int
}

// A ticket is open until support answers it, answered until the customer
// replies (open again) or support resolves it, and resolved for good.
const (
	ticketOpen     = "open"
	ticketAnswered = "answered"
	ticketResolved = "resolved"
)

func ticketStatus(status string) bool {
	switch status {
	case ticketOpen, ticketAnswered, ticketResolved:
		return true
	}
	return false
}

// keptTickets bounds the tickets kept; keep names the one that goes for a
// new one. maxMessages ends a long conversation in a new
// ticket; together they hold the Support API under about 160 MiB at the
// largest messages.
const (
	keptTickets = 1000
	maxMessages = 20
	minSubject  = 5
	maxSubject  = 120
	maxMessage  = 2000
	minOrder    = 8
	maxOrder    = 23
	minRef      = 16
	maxRef      = 64
)

type support struct {
	tickets []Ticket
	held    map[string]*int // the count each customer's tickets share
	next    int
	orders  *serviceClient
	faults  *faults // the failed calls to orders
	// outside runs the call to Orders without the service lock.
	outside func(context.Context, func(context.Context))
	// epoch counts resets: a request that waited outside the lock while the
	// data was replaced must not write its result into the new data.
	epoch int
}

func (d *support) close() { d.orders.close() }

func (d *support) reset() {
	// The day before the process started, after the seed's recent orders.
	at := seedDay.AddDate(0, 0, -1).Add(5 * time.Hour)
	order := "ORD-1002"
	d.tickets, d.held = nil, map[string]*int{}
	d.keep(Ticket{
		ID: "TKT-1001", Customer: "cust-002", CustomerName: displayName("cust-002"), Order: &order, Subject: "Missing item", Status: ticketOpen,
		Messages:  []Message{newMessage("customer", "cust-002", "One item was missing from my delivery.", at)},
		CreatedAt: at,
	})
	d.next = 1002
	d.epoch++
}
func (d *support) snapshot() any {
	return struct {
		Tickets []Ticket `json:"tickets"`
		Next    int      `json:"next"`
	}{d.tickets, d.next}
}
func (d *support) find(id string) *Ticket {
	for i := range d.tickets {
		if d.tickets[i].ID == id {
			return &d.tickets[i]
		}
	}
	return nil
}

// keep adds a new ticket and, when the list is full, lets one go for it. So
// that no customer can push out the open tickets of the others, that is the
// oldest resolved one, else the oldest of the customer who holds the most.
func (d *support) keep(ticket Ticket) {
	held := d.held[ticket.Customer]
	if held == nil {
		held = new(int)
		d.held[ticket.Customer] = held
	}
	*held++
	ticket.held = held
	if len(d.tickets) >= keptTickets {
		i := d.expendable()
		gone := d.tickets[i]
		*gone.held--
		if *gone.held == 0 {
			delete(d.held, gone.Customer)
		}
		d.tickets = slices.Delete(d.tickets, i, i+1)
	}
	d.tickets = append(d.tickets, ticket)
}

// expendable is the position of the ticket that keep lets go.
func (d *support) expendable() int {
	first, most := 0, 0
	for i := range d.tickets {
		ticket := &d.tickets[i]
		if ticket.Status == ticketResolved {
			return i
		}
		if *ticket.held > most {
			first, most = i, *ticket.held
		}
	}
	return first
}

func seesTicket(r *http.Request, ticket Ticket) bool {
	return hasRole(r, "SUPPORT") || hasRole(r, "CUSTOMER") && ticket.Customer == r.Header.Get(policy.SubjectHeader)
}
func (d *support) handle(r *http.Request, body []byte) result {
	subject := r.Header.Get(policy.SubjectHeader)
	if subject == "" {
		return notFound()
	}
	if r.URL.Path == "/support/tickets" && r.Method == http.MethodPost {
		if !hasRole(r, "CUSTOMER") {
			return notFound()
		}
		var request struct {
			Subject    string  `json:"subject"`
			Message    string  `json:"message"`
			Order      *string `json:"order"`
			RequestRef *string `json:"request_ref"`
		}
		if rejected := decodeBody(r, body, ticketBody, &request); rejected != nil {
			return *rejected
		}
		// The lengths bound one stored ticket; a value outside them is refused with 400.
		if !length(request.Subject, minSubject, maxSubject) || !length(request.Message, 1, maxMessage) || request.Order != nil && !orderReference(*request.Order) || request.RequestRef != nil && !length(*request.RequestRef, minRef, maxRef) {
			return failure(http.StatusBadRequest, "invalid_request", "Check the ticket subject, message and references.", "")
		}
		if request.Order != nil {
			if refused := d.ownOrder(r.Context(), subject, *request.Order); refused != nil {
				return *refused
			}
		}
		now := time.Now().UTC()
		ticket := Ticket{
			ID: fmt.Sprintf("TKT-%04d", d.next), Customer: subject, CustomerName: displayName(subject), Order: request.Order, RequestRef: request.RequestRef,
			Subject: request.Subject, Status: ticketOpen, Messages: []Message{newMessage("customer", subject, request.Message, now)}, CreatedAt: now,
		}
		d.next++
		d.keep(ticket)
		return result{status: http.StatusCreated, body: map[string]any{"ticket": ticket}, effect: "created " + ticket.ID}
	}
	if (r.URL.Path == "/support/mine" || r.URL.Path == "/support/queue") && r.Method == http.MethodGet {
		return d.list(r, subject)
	}
	if id, ok := oneID(r.URL.Path, "/support/ticket/"); ok && r.Method == http.MethodGet {
		if _, ok := query(r); !ok {
			return invalidQuery()
		}
		ticket := d.find(id)
		if ticket == nil || !seesTicket(r, *ticket) {
			return notFound()
		}
		return result{status: http.StatusOK, body: map[string]any{"ticket": *ticket}}
	}
	if id, ok := oneID(r.URL.Path, "/support/reply/"); ok && r.Method == http.MethodPost {
		ticket := d.find(id)
		if ticket == nil || !seesTicket(r, *ticket) {
			return notFound()
		}
		if ticket.Status == ticketResolved {
			return failure(http.StatusConflict, "invalid_transition", "This ticket is resolved. Start a new ticket for another question.", "")
		}
		if len(ticket.Messages) >= maxMessages {
			return failure(http.StatusConflict, "ticket_full", "This ticket has reached its message limit. Start a new ticket to continue.", "")
		}
		var request struct {
			Message string `json:"message"`
		}
		if rejected := decodeBody(r, body, ticketBody, &request); rejected != nil {
			return *rejected
		}
		if !length(request.Message, 1, maxMessage) {
			return failure(http.StatusBadRequest, "invalid_request", fmt.Sprintf("Enter a message of 1 to %d characters.", maxMessage), "message")
		}
		from := "customer"
		ticket.Status = ticketOpen
		if hasRole(r, "SUPPORT") {
			from = "agent"
			ticket.Status = ticketAnswered
		}
		ticket.Messages = append(ticket.Messages, newMessage(from, subject, request.Message, time.Now().UTC()))
		return result{status: http.StatusOK, body: map[string]any{"ticket": *ticket}, effect: "replied " + id}
	}
	if id, ok := oneID(r.URL.Path, "/support/resolve/"); ok && r.Method == http.MethodPost {
		ticket := d.find(id)
		if ticket == nil || !hasRole(r, "SUPPORT") {
			return notFound()
		}
		if len(body) != 0 {
			return failure(http.StatusBadRequest, "invalid_request", "This operation accepts no request body.", "")
		}
		ticket.Status = ticketResolved
		return result{status: http.StatusOK, body: map[string]any{"ticket": *ticket}, effect: "resolved " + id}
	}
	return notFound()
}

func newMessage(from, author, body string, at time.Time) Message {
	return Message{From: from, Author: author, AuthorName: displayName(author), Body: body, At: at}
}

// displayName is the seed user's name for an account ID. An unknown ID, which
// a verified token cannot normally carry, is shown as the ID itself.
func displayName(id string) string {
	if user, ok := userByID(id); ok {
		return user.Name
	}
	return id
}

// orderReference reports that value has the form of an order ID Orders makes:
// ORD- and 4 to 19 ASCII digits, minOrder to maxOrder characters in all.
func orderReference(value string) bool {
	digits, found := strings.CutPrefix(value, orderPrefix)
	if !found || len(value) < minOrder || len(value) > maxOrder {
		return false
	}
	for _, digit := range []byte(digits) {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
