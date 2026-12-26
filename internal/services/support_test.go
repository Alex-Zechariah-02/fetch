// The Support API: its contract answers, its ticket and message bounds and
// the query parameter its contract declares.

package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSupportContract(t *testing.T) {
	_, orders := newCommerce(t)
	s := supportWith(t, orders)
	for _, tc := range []struct {
		method, path, body, subject, roles, contains string
		status                                       int
	}{
		{"GET", "/support/mine", "", "cust-002", "CUSTOMER", "TKT-1001", http.StatusOK},
		{"GET", "/support/queue?status=open", "", "support-01", "SUPPORT", "TKT-1001", http.StatusOK},
		{"GET", "/support/ticket/TKT-1001", "", "cust-001", "CUSTOMER", "not_found", http.StatusNotFound},
		{"GET", "/support/ticket/TKT-1001", "", "cust-002", "CUSTOMER", "Missing item", http.StatusOK},
		{"POST", "/support/reply/TKT-1001", `{"message":"We are checking this for you."}`, "support-01", "SUPPORT", `"status":"answered"`, http.StatusOK},
		{"GET", "/support/queue?status=answered", "", "support-01", "SUPPORT", "TKT-1001", http.StatusOK},
		{"POST", "/support/reply/TKT-1001", `{"message":"Thank you for checking."}`, "cust-002", "CUSTOMER", `"status":"open"`, http.StatusOK},
		{"POST", "/support/resolve/TKT-1001", "", "support-01", "SUPPORT", `"status":"resolved"`, http.StatusOK},
		{"GET", "/support/queue?status=resolved", "", "support-01", "SUPPORT", "TKT-1001", http.StatusOK},
		{"POST", "/support/reply/TKT-1001", `{"message":"Another question"}`, "cust-002", "CUSTOMER", "invalid_transition", http.StatusConflict},
		{"POST", "/support/tickets", `{"subject":"Delivery question","message":"Where is my delivery?","order":"ORD-1001","request_ref":"0123456789abcdef"}`, "cust-001", "CUSTOMER", "TKT-1002", http.StatusCreated},
		{"GET", "/support/queue?status=bad", "", "support-01", "SUPPORT", "invalid_query", http.StatusBadRequest},
		{"GET", "/support/mine?status=open", "", "cust-001", "CUSTOMER", "invalid_query", http.StatusBadRequest},
		// Another customer's order is refused like one that does not exist.
		{"POST", "/support/tickets", `{"subject":"Delivery question","message":"Where is it?","order":"ORD-1002"}`, "cust-001", "CUSTOMER", "invalid_order", http.StatusUnprocessableEntity},
		{"POST", "/support/tickets", `{"subject":"Delivery question","message":"Where is it?","order":"ORD-9999"}`, "cust-001", "CUSTOMER", "invalid_order", http.StatusUnprocessableEntity},
		{"POST", "/support/tickets", `{"subject":"tiny","message":"Hello"}`, "cust-001", "CUSTOMER", "invalid_request", http.StatusBadRequest},
		{"POST", "/support/reply/TKT-1002", `{"message":""}`, "cust-001", "CUSTOMER", "invalid_request", http.StatusBadRequest},
	} {
		w := serviceRequest(s, fixture{method: tc.method, path: tc.path, body: tc.body, subject: tc.subject, roles: tc.roles})
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.contains) || w.Header().Get("X-Service") != "support" {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	w := serviceRequest(s, fixture{method: "GET", path: "/support/ticket/TKT-1002", subject: "cust-001", roles: "CUSTOMER"})
	var body map[string]map[string]json.RawMessage
	if json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body["ticket"]) != 9 {
		t.Fatalf("ticket fields: %s", w.Body)
	}
	// Staff read names, not account IDs: the ticket and each message carry
	// the seed user's display name.
	var named struct {
		Ticket struct {
			CustomerName string `json:"customer_name"`
			Messages     []struct {
				AuthorName string `json:"author_name"`
			} `json:"messages"`
		} `json:"ticket"`
	}
	if json.Unmarshal(w.Body.Bytes(), &named) != nil || named.Ticket.CustomerName != "Customer 1" || len(named.Ticket.Messages) == 0 || named.Ticket.Messages[0].AuthorName != "Customer 1" {
		t.Fatalf("ticket names: %s", w.Body)
	}
}

// The ticket lists page, newest first, and give summaries: a preview of the
// last message, never the messages themselves.
func TestSupportListsPage(t *testing.T) {
	secrets := newSecrets()
	s := newService(t, Config{Name: "support", Keys: secrets.keys("support"), OrdersURL: unusedOrders})
	for i := range 3 {
		body := fmt.Sprintf(`{"subject":"Question %d","message":"%s"}`, i, strings.Repeat("é", 200))
		if w := serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: body, subject: "cust-001", roles: "CUSTOMER"}); w.Code != http.StatusCreated {
			t.Fatalf("ticket %d: %d %s", i, w.Code, w.Body)
		}
	}
	var replied struct {
		Ticket Ticket `json:"ticket"`
	}
	w := serviceRequest(s, fixture{method: "POST", path: "/support/reply/TKT-1003", body: `{"message":"` + strings.Repeat("ü", 121) + `"}`, subject: "cust-001", roles: "CUSTOMER"})
	if json.Unmarshal(w.Body.Bytes(), &replied) != nil || len(replied.Ticket.Messages) != 2 {
		t.Fatalf("reply: %d %s", w.Code, w.Body)
	}
	var page struct {
		Items []map[string]json.RawMessage `json:"items"`
		Next  string                       `json:"next"`
	}
	w = serviceRequest(s, fixture{method: "GET", path: "/support/queue?limit=2", subject: "support-01", roles: "SUPPORT"})
	if json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 2 || page.Next != "TKT-1003" || string(page.Items[0]["id"]) != `"TKT-1004"` {
		t.Fatalf("first page: %s", w.Body)
	}
	// TKT-1003 has a reply, so its last message is not its first.
	for i, want := range []struct{ preview, count, at string }{
		{strings.Repeat("é", 120) + "…", "1", ""},
		{strings.Repeat("ü", 120) + "…", "2", replied.Ticket.Messages[1].At.Format(`"` + time.RFC3339Nano + `"`)},
	} {
		var previewText string
		item := page.Items[i]
		if _, found := item["messages"]; found || json.Unmarshal(item["preview"], &previewText) != nil || previewText != want.preview || string(item["message_count"]) != want.count || want.at != "" && string(item["updated_at"]) != want.at {
			t.Fatalf("list item %d is not the summary of its last message: %s", i, w.Body)
		}
	}
	w = serviceRequest(s, fixture{method: "GET", path: "/support/queue?limit=2&after=" + page.Next, subject: "support-01", roles: "SUPPORT"})
	page.Next = ""
	if json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) != 2 || page.Next != "" || string(page.Items[1]["id"]) != `"TKT-1001"` {
		t.Fatalf("second page: %s", w.Body)
	}
}

// The Support API keeps 1,000 tickets and at most 20 messages in one ticket. The customer who fills the list loses the oldest ticket, not
// the one who opened TKT-1001 before.
func TestSupportBounds(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s, err := New(t.Context(), Config{Name: "support", Keys: secrets.keys("support"), OrdersURL: unusedOrders})
	if err != nil {
		t.Fatal(err)
	}
	const tickets, messages = 1000, 20
	for i := range messages - 1 {
		if w := serviceRequest(s, fixture{method: "POST", path: "/support/reply/TKT-1001", body: `{"message":"More detail."}`, subject: "cust-002", roles: "CUSTOMER"}); w.Code != http.StatusOK {
			t.Fatalf("reply %d: %d %s", i+2, w.Code, w.Body)
		}
	}
	if w := serviceRequest(s, fixture{method: "POST", path: "/support/reply/TKT-1001", body: `{"message":"One more."}`, subject: "cust-002", roles: "CUSTOMER"}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "ticket_full") {
		t.Fatalf("reply past the message limit: %d %s", w.Code, w.Body)
	}
	placed := []string{}
	for i := range tickets {
		w := serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: `{"subject":"Question","message":"Hello"}`, subject: "cust-001", roles: "CUSTOMER"})
		var created struct {
			Ticket struct {
				ID string `json:"id"`
			} `json:"ticket"`
		}
		if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &created) != nil {
			t.Fatalf("ticket %d: %d %s", i, w.Code, w.Body)
		}
		placed = append(placed, created.Ticket.ID)
	}
	retained := []string{}
	after := ""
	for range tickets {
		w := serviceRequest(s, fixture{method: "GET", path: "/support/queue?limit=100" + after, subject: "support-01", roles: "SUPPORT"})
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Next string `json:"next"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("queue?limit=100%s: %d %s", after, w.Code, w.Body)
		}
		for _, item := range page.Items {
			retained = append(retained, item.ID)
		}
		if page.Next == "" {
			break
		}
		after = "&after=" + page.Next
	}
	oldest, newest := "", ""
	if len(retained) > 0 {
		oldest, newest = retained[len(retained)-1], retained[0]
	}
	if len(retained) != tickets || oldest != "TKT-1001" || retained[len(retained)-2] != placed[1] || newest != placed[len(placed)-1] {
		t.Fatalf("kept %d tickets, %s to %s, want TKT-1001, then %s to %s", len(retained), oldest, newest, placed[1], placed[len(placed)-1])
	}
}

func TestFullSupportChoosesTheTicketThatGoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		first    string // the customers of the oldest tickets, a letter each
		resolved []int  // the positions of the resolved ones
		opener   string
		want     int
	}{
		{"oldest resolved", "abbb", []int{2, 3}, "c", 2},
		{"most tickets", "abcbb", nil, "a", 1},
		{"the new ticket counts", "abbcc", nil, "c", 3},
		{"all alike", "abc", nil, "d", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &support{held: map[string]*int{}}
			for i := range keptTickets {
				ticket := Ticket{ID: strconv.Itoa(i), Customer: strconv.Itoa(i), Status: ticketOpen}
				if i < len(tc.first) {
					ticket.Customer = tc.first[i : i+1]
				}
				if slices.Contains(tc.resolved, i) {
					ticket.Status = ticketResolved
				}
				d.keep(ticket)
			}
			d.keep(Ticket{ID: "new", Customer: tc.opener, Status: ticketOpen})
			if len(d.tickets) != keptTickets || d.tickets[keptTickets-1].ID != "new" {
				t.Fatalf("%d tickets kept, the last one %s", len(d.tickets), d.tickets[len(d.tickets)-1].ID)
			}
			if i := slices.IndexFunc(d.tickets, func(kept Ticket) bool { return kept.ID == strconv.Itoa(tc.want) }); i >= 0 {
				t.Fatalf("ticket %d stayed, want it to go", tc.want)
			}
			counted := 0
			for _, held := range d.held {
				counted += *held
			}
			if counted != keptTickets {
				t.Fatalf("the customers' counts add up to %d, want %d", counted, keptTickets)
			}
		})
	}
}

// The queue's status filter is declared in the contract with the values the
// handler accepts.
func TestSupportContractDeclaresStatus(t *testing.T) {
	t.Parallel()
	status, found := readOperation(t, "support", "get", "/support/queue").queries()["status"]
	if want := []string{ticketOpen, ticketAnswered, ticketResolved}; !found || !sameSet(status.Schema.Enum, want) {
		t.Errorf("the /support/queue contract declares the statuses %q, want %q", status.Schema.Enum, want)
	}
}

// An Orders answer Support cannot read, or one that names no customer, is an
// Orders failure: the ticket is refused as unavailable, not as the customer's
// wrong order.
func TestSupportTicketUnreadableOrdersAnswer(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	for _, answer := range []string{"not json", "{}", `{"order":{}}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write([]byte(answer)); err != nil {
				t.Error(err)
				return
			}
		}))
		t.Cleanup(server.Close)
		s := newService(t, Config{Name: "support", Keys: secrets.keys("support"), OrdersURL: server.URL})
		w := serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: `{"subject":"Delivery question","message":"Where is it?","order":"ORD-1001"}`, subject: "cust-001", roles: "CUSTOMER"})
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "orders_unavailable") {
			t.Errorf("Orders answering %s: %d %s", answer, w.Code, w.Body)
		}
	}
}

// A ticket whose order check began before a reset is refused rather than
// written into the reset data.
func TestSupportTicketResetDuringOrderCheck(t *testing.T) {
	_, orders := newCommerce(t)
	s := supportWith(t, orders)
	secrets := newSecrets()
	d, ok := s.data.(*support)
	if !ok {
		t.Fatalf("support data is %T", s.data)
	}
	started := make(chan struct{})
	release, unblock := context.WithCancel(context.Background())
	defer unblock()
	outside := d.outside
	d.outside = func(ctx context.Context, call func(context.Context)) {
		outside(ctx, func(ctx context.Context) {
			call(ctx)
			close(started)
			<-release.Done()
		})
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- serviceRequest(s, fixture{method: "POST", path: "/support/tickets", body: `{"subject":"Delivery question","message":"Where is it?","order":"ORD-1001"}`, subject: "cust-001", roles: "CUSTOMER"})
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the order check never waited outside the lock")
	}
	w := httptest.NewRecorder()
	s.Control(secrets.control).ServeHTTP(w, controlRequestWith(secrets.control, "POST", "/reset"))
	if w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	unblock()
	select {
	case w = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the ticket request never answered")
	}
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "orders_unavailable") {
		t.Fatalf("ticket after reset: %d %s", w.Code, w.Body)
	}
	if w := serviceRequest(s, fixture{method: "GET", path: "/support/ticket/TKT-1002", subject: "support-01", roles: "SUPPORT"}); w.Code != http.StatusNotFound {
		t.Fatalf("ticket written after reset: %d %s", w.Code, w.Body)
	}
}
