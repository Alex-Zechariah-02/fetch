// Property tests of the rider board: random moves on one Orders service, with
// the board and the jobs pages compared after each move against a full walk
// of the order list.

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// boardRiders are the riders the moves draw from.
func boardRiders() []string { return []string{"rider-01", "rider-02", "rider-03"} }

// boardMachine drives one Orders service: its actions are the requests a
// merchant, rider or customer can send, plus list writes a seed or a
// migration would make, retention trims and resets.
type boardMachine struct {
	s       *Service
	d       *orders
	trimmed bool // a trim fills 10,000 orders, so one run makes one
}

// pick draws the position of an order with status want when the list has one,
// else of any order, so refused moves still happen.
func (m *boardMachine) pick(t *rapid.T, want string) int {
	choices := []int{}
	for i := range m.d.list {
		if m.d.list[i].Status == want {
			choices = append(choices, i)
		}
	}
	if len(choices) > 0 {
		return choices[rapid.IntRange(0, len(choices)-1).Draw(t, "position")]
	}
	return rapid.IntRange(0, len(m.d.list)-1).Draw(t, "position")
}

// caller is a subject and roles for the action on order: its merchant's
// owner, its customer, or a drawn rider (its own for a delivery).
func (m *boardMachine) caller(t *rapid.T, action string, order Order) (string, string) {
	switch action {
	case "accept", "ready":
		return "merchant-" + order.Merchant[4:], "MERCHANT"
	case "cancel":
		return order.Customer, "CUSTOMER"
	case "deliver":
		if order.Rider != nil {
			return *order.Rider, "RIDER"
		}
	}
	return rapid.SampledFrom(boardRiders()).Draw(t, "rider"), "RIDER"
}

// step sends the action for a drawn order; a refusal is a valid move.
func (m *boardMachine) step(t *rapid.T, action string) {
	want := ""
	for _, step := range orderSteps() {
		if step.action == action {
			want = step.from
		}
	}
	var id, subject, roles string
	m.d.locked(func() {
		if len(m.d.list) == 0 {
			return
		}
		order := m.d.list[m.pick(t, want)]
		id = order.ID
		subject, roles = m.caller(t, action, order)
	})
	if id == "" {
		return
	}
	w := serviceRequest(m.s, fixture{method: http.MethodPost, path: "/orders/" + action + "/" + id, subject: subject, roles: roles})
	if w.Code != http.StatusOK && w.Code != http.StatusConflict && w.Code != http.StatusNotFound {
		t.Fatalf("%s %s: %d %s", action, id, w.Code, w.Body)
	}
}

func (m *boardMachine) Accept(t *rapid.T)  { m.step(t, "accept") }
func (m *boardMachine) Ready(t *rapid.T)   { m.step(t, "ready") }
func (m *boardMachine) Pickup(t *rapid.T)  { m.step(t, "pickup") }
func (m *boardMachine) Deliver(t *rapid.T) { m.step(t, "deliver") }
func (m *boardMachine) Cancel(t *rapid.T)  { m.step(t, "cancel") }

// order draws an order for a direct write: a random state, a rider for
// picked-up ones and sometimes for the rest, so hand-made orders reach
// states a transition never produces.
func (m *boardMachine) order(t *rapid.T) Order {
	statuses := orderStatuses()
	status := rapid.SampledFrom(statuses[:]).Draw(t, "status")
	order := Order{ID: orderID(m.d.next),
		Customer:  rapid.SampledFrom([]string{"cust-001", "cust-002", "cust-003"}).Draw(t, "customer"),
		Merchant:  rapid.SampledFrom([]string{"MER-001", "MER-002", "MER-003", "MER-004", "MER-005", "MER-006"}).Draw(t, "merchant"),
		Status:    status,
		Payment:   paymentCash,
		CreatedAt: time.Now().UTC()}
	if status == orderPicked || rapid.IntRange(0, 3).Draw(t, "assigned") == 0 {
		rider := rapid.SampledFrom(boardRiders()).Draw(t, "rider")
		order.Rider = &rider
	}
	return order
}

// Grow appends drawn orders and indexes again, as a bulk write would.
func (m *boardMachine) Grow(t *rapid.T) {
	m.d.locked(func() {
		for range rapid.IntRange(1, 4).Draw(t, "orders") {
			m.d.list = append(m.d.list, m.order(t))
			m.d.next++
		}
		m.d.reindex()
	})
}

// Trim fills the list past the retention bound so a trim drops a batch.
func (m *boardMachine) Trim(t *rapid.T) {
	if m.trimmed {
		t.Skip("trimmed before")
	}
	m.trimmed = true
	m.d.locked(func() {
		full := m.d.seeded + 2*m.d.retention()
		m.d.list = slices.Grow(m.d.list, max(0, full-len(m.d.list)))
		for len(m.d.list) < full {
			// A few drawn orders among delivered ones keep the pages that Check reads short.
			order := Order{ID: orderID(m.d.next), Merchant: "MER-001", Customer: "cust-001", Status: orderDelivered}
			if len(m.d.list)%100 == 0 {
				order = m.order(t)
			}
			m.d.list = append(m.d.list, order)
			m.d.next++
		}
		m.d.trim()
	})
}

// Reset restores the seed, which rebuilds the index and the board.
func (m *boardMachine) Reset(t *rapid.T) {
	m.d.locked(m.d.reset)
}

// jobsPage is the answer of GET /orders/jobs.
type jobsPage struct {
	Available []Job   `json:"available"`
	Mine      []Order `json:"mine"`
	Next      string  `json:"next"`
}

func (m *boardMachine) readJobs(t *rapid.T, path, rider string) jobsPage {
	w := serviceRequest(m.s, fixture{method: "GET", path: path, subject: rider, roles: "RIDER"})
	var page jobsPage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
		t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
	}
	return page
}

// Check walks the whole list and compares the board and the jobs pages
// against it. The walk borrows nothing from the board's own code.
func (m *boardMachine) Check(t *rapid.T) {
	var waiting []int
	carried := map[string][]int{}
	m.d.locked(func() {
		for i := range m.d.list {
			order := &m.d.list[i] // a copy of each order is slow under the race detector
			if order.Status == orderReady && order.Rider == nil {
				waiting = append(waiting, i)
			}
			if order.Status == orderPicked && order.Rider != nil {
				carried[*order.Rider] = append(carried[*order.Rider], i)
			}
		}
		if !slices.Equal(m.d.board.waiting, waiting) {
			t.Fatalf("waiting %v, want %v", m.d.board.waiting, waiting)
		}
		if len(m.d.board.carried) != len(carried) {
			t.Fatalf("carried %v, want %v", m.d.board.carried, carried)
		}
		for rider, at := range carried {
			if !slices.Equal(m.d.board.carried[rider], at) {
				t.Fatalf("carried[%s] %v, want %v", rider, m.d.board.carried[rider], at)
			}
		}
	})
	// The jobs pages must list every waiting order, oldest first.
	wantJobs := []string{}
	for _, i := range waiting {
		wantJobs = append(wantJobs, m.d.list[i].ID)
	}
	got := []string{}
	after := ""
	limit := max(2, len(waiting)/3) // at most five pages, so a long list costs few requests
	for range len(m.d.list) + 2 {
		path := fmt.Sprintf("/orders/jobs?limit=%d", limit)
		if after != "" {
			path += "&after=" + after
		}
		page := m.readJobs(t, path, "rider-01")
		for _, job := range page.Available {
			got = append(got, job.ID)
		}
		if page.Next == "" {
			break
		}
		after = page.Next
	}
	if !slices.Equal(got, wantJobs) {
		t.Fatalf("jobs pages %v, want %v", got, wantJobs)
	}
	for _, rider := range boardRiders() {
		page := m.readJobs(t, "/orders/jobs?limit=1", rider)
		mine := []string{}
		for _, order := range page.Mine {
			mine = append(mine, order.ID)
		}
		want := []string{}
		for _, i := range carried[rider] {
			want = append(want, m.d.list[i].ID)
		}
		if !slices.Equal(mine, want) {
			t.Fatalf("mine[%s] %v, want %v", rider, mine, want)
		}
	}
}

// TestBoardMatchesTheList drives random moves and, after each, compares the
// board and the jobs answers with a full walk of the list.
func TestBoardMatchesTheList(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
		d, ok := s.data.(*orders)
		if !ok {
			rt.Fatalf("orders data is %T", s.data)
		}
		m := &boardMachine{s: s, d: d}
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

// TestBoardForgetsAnIdleRider checks a rider's entry leaves the board once
// its last carried order is delivered.
func TestBoardForgetsAnIdleRider(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: unusedOrders})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	d.locked(func() {
		d.list = append(d.list, Order{ID: orderID(d.next), Status: orderReady, Merchant: "MER-001", Customer: "cust-001"})
		d.next++
		d.reindex()
	})
	id := d.list[len(d.list)-1].ID
	for _, action := range []string{"pickup", "deliver"} {
		w := serviceRequest(s, fixture{method: http.MethodPost, path: "/orders/" + action + "/" + id, subject: "rider-03", roles: "RIDER"})
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", action, id, w.Code, w.Body)
		}
	}
	d.locked(func() {
		if _, found := d.board.carried["rider-03"]; found {
			t.Fatalf("rider-03 still carried: %v", d.board.carried["rider-03"])
		}
	})
}
