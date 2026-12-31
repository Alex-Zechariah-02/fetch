// The Orders API: its records, its data and the routing of its requests.
// Orders are held in placement order with an index by ID, so a read finds an
// order, a page or a customer's mart history without scanning the list.

package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

type Address struct {
	Line1    string `json:"line1"`
	Line2    string `json:"line2"`
	Postcode string `json:"postcode"`
	City     string `json:"city"`
	State    string `json:"state"`
}
type TimelineEntry struct {
	Status string    `json:"status"`
	At     time.Time `json:"at"`
}
type Order struct {
	ID           string          `json:"id"`
	Customer     string          `json:"customer"`
	Merchant     string          `json:"merchant"`
	MerchantName string          `json:"merchant_name"`
	Items        []PricedLine    `json:"items"`
	Subtotal     int64           `json:"subtotal_sen"`
	DeliveryFee  int64           `json:"delivery_fee_sen"`
	Total        int64           `json:"total_sen"`
	Payment      string          `json:"payment"`
	Address      Address         `json:"address"`
	Note         string          `json:"note"`
	Status       string          `json:"status"`
	Rider        *string         `json:"rider"`
	Timeline     []TimelineEntry `json:"timeline"`
	CreatedAt    time.Time       `json:"created_at"`
}
type orderRequest struct {
	Merchant string  `json:"merchant"`
	Items    []Line  `json:"items"`
	Address  Address `json:"address"`
	Payment  string  `json:"payment"`
	Note     string  `json:"note"`
	Total    *int64  `json:"total_sen"` // the total the customer agreed to; nil when the caller names none
}
type savedOrderResult struct {
	digest [32]byte
	status int
	body   json.RawMessage
}
type orders struct {
	inventory *serviceClient
	faults    *faults // the failed calls to inventory
	owner     string
	list      []Order        // in placement order, oldest first
	index     map[string]int // position in list by order ID
	// martOrders counts each customer's uncancelled Mart orders: the first has free delivery.
	martOrders     map[string]int
	seeded         int // orders in the seed, which a measurement run keeps
	wallets        map[string]int64
	next           int
	idempotency    map[string]savedOrderResult
	reservations   map[string]string
	pendingRelease map[string]backoff
	refunds        map[string]refund // wallet credits that depend on an uncertain delivery's outcome
	// queue holds the tries of pending releases, earliest due first.
	queue tries
	// outside runs a call to Inventory without the service lock; locked runs
	// the compensation worker's turns under it.
	outside func(context.Context, func(context.Context))
	locked  func(func())
	// retrying is set while the compensation worker runs; stop ends it, and
	// workers owns it so close waits for its end.
	retrying bool
	stop     chan struct{}
	// wake tells the compensation worker that a key pended or a release ended.
	wake    chan struct{}
	workers sync.WaitGroup
	// epoch counts resets: a request that waited outside the lock while the
	// data was replaced must not write its result into the new data.
	epoch int
	// Reports cursors also expire when retention removes older orders or a cancellation leaves one out of the sales.
	pageEpoch int
	// A stock commit holds a read lock until its delivery is recorded. Reset
	// and retention acquire the write lock before removing orders.
	retirement sync.RWMutex
	// releasing and placing hold reservation keys and checkout scopes while their Inventory call runs.
	releasing map[string]bool
	placing   map[string]chan struct{}
	measure   bool     // also the load accounts' wallets
	recent    arrivals // checkout identities, oldest first
	board     board
}

// The payment methods of a checkout.
const (
	paymentCash   = "cash"
	paymentWallet = "wallet"
)

func payments() []string { return []string{paymentCash, paymentWallet} }

// orderPrefix starts every order ID.
const orderPrefix = "ORD-"

func orderID(n int) string {
	return fmt.Sprintf("%s%04d", orderPrefix, n)
}

func states() [16]string {
	return [16]string{"Johor", "Kedah", "Kelantan", "Melaka", "Negeri Sembilan", "Pahang", "Perak", "Perlis", "Pulau Pinang", "Sabah", "Sarawak", "Selangor", "Terengganu", "Wilayah Persekutuan Kuala Lumpur", "Wilayah Persekutuan Labuan", "Wilayah Persekutuan Putrajaya"}
}

// reset restores the seed. A reset of the running service goes through
// restart, which also settles the old reservations.
func (d *orders) reset() {
	d.list = seedOrders()
	d.seeded = len(d.list)
	d.reindex()
	d.recount()
	d.recent = measured(d.measure, keyLife)
	d.wallets = map[string]int64{"cust-001": walletSeed, "cust-002": walletSeed, "cust-003": walletSeed}
	if d.measure {
		for _, user := range loadUsers() {
			d.wallets[user.ID] = walletSeed
		}
	}
	d.next = nextNumber(d.list)
	d.idempotency = map[string]savedOrderResult{}
	d.reservations = map[string]string{}
	d.pendingRelease = map[string]backoff{}
	d.refunds = map[string]refund{}
	d.queue = nil
	d.releasing = map[string]bool{}
	d.placing = map[string]chan struct{}{}
	d.epoch++
	d.pageEpoch++
}

func (d *orders) reindex() {
	d.index = make(map[string]int, len(d.list))
	d.board = board{carried: map[string][]int{}}
	for i, order := range d.list {
		d.index[order.ID] = i
		d.board.add(i, &order)
	}
}

// recount counts each customer's Mart orders in the list, at reset only:
// retention drops orders but never a customer's count of them.
func (d *orders) recount() {
	d.martOrders = map[string]int{}
	for _, order := range d.list {
		if martOrder(order) {
			d.martOrders[order.Customer]++
		}
	}
}

// martOrder reports an order at a mart merchant that is not cancelled.
func martOrder(order Order) bool {
	return order.Status != orderCancelled && martMerchants()[order.Merchant]
}

func (d *orders) close() {
	// Under the lock: a pend either registers its worker before Wait or sees the stop.
	d.locked(func() { close(d.stop) })
	d.workers.Wait()
	d.inventory.close()
}
func (d *orders) snapshot() any {
	return struct {
		Orders  []Order          `json:"orders"`
		Wallets map[string]int64 `json:"wallets"`
		Next    int              `json:"next"`
		Pending int              `json:"pending_releases"`
	}{d.list, d.wallets, d.next, len(d.pendingRelease)}
}
func (d *orders) find(id string) *Order {
	i, found := d.index[id]
	if !found {
		return nil
	}
	return &d.list[i]
}

// freeMart is the quote's reason for free delivery: the customer's first
// order at a mart merchant.
const freeMart = "first_mart_order"

func (d *orders) fee(subject string, merchant Merchant) (int64, *string) {
	if merchant.Section == sectionMart && d.martOrders[subject] == 0 {
		reason := freeMart
		return 0, &reason
	}
	return merchant.DeliveryFee, nil
}
func (d *orders) handle(r *http.Request, body []byte) result {
	if r.Method == http.MethodPost && r.URL.Path == "/orders" {
		return d.create(r, body)
	}
	if r.Method == http.MethodPost {
		if len(body) != 0 {
			return failure(http.StatusBadRequest, "invalid_request", "This operation accepts no request body.", "")
		}
		for _, step := range orderSteps() {
			if id, ok := oneID(r.URL.Path, "/orders/"+step.action+"/"); ok {
				return d.transition(r, id, step.action)
			}
		}
	}
	if r.Method != http.MethodGet {
		return notFound()
	}
	path := r.URL.Path
	subject := r.Header.Get(policy.SubjectHeader)
	if path == "/orders/wallet" {
		if _, ok := query(r); !ok {
			return invalidQuery()
		}
		balance, found := d.wallets[subject]
		if !found || !hasRole(r, "CUSTOMER") {
			return notFound()
		}
		return result{status: http.StatusOK, body: map[string]any{"balance_sen": balance}}
	}
	if path == "/orders/quote" {
		return d.quote(r, subject)
	}
	if id, ok := oneID(path, "/orders/detail/"); ok {
		if _, ok := query(r); !ok {
			return invalidQuery()
		}
		order := d.find(id)
		if order == nil || !seesOrder(r, *order) {
			return notFound()
		}
		return result{status: http.StatusOK, body: map[string]any{"order": *order}}
	}
	if id, ok := oneID(path, orderPath); ok {
		// Support checks a ticket's order reference: the order and its customer only.
		order := d.find(id)
		if order == nil {
			return notFound()
		}
		return result{status: http.StatusOK, body: map[string]any{"order": map[string]string{"id": order.ID, "customer": order.Customer}}}
	}
	if path == "/orders/jobs" {
		return d.jobs(r, subject)
	}
	if path == "/orders" || path == "/orders/mine" || path == "/orders/merchant" || path == internalOrders {
		return d.page(r, path, subject)
	}
	return notFound()
}

// quote is a customer's delivery fee at a merchant, read from Inventory.
func (d *orders) quote(r *http.Request, subject string) result {
	q, ok := query(r, "merchant")
	if !ok || q.Get("merchant") == "" {
		return invalidQuery()
	}
	if _, found := d.wallets[subject]; !found || !hasRole(r, "CUSTOMER") {
		return notFound()
	}
	var status int
	var body []byte
	var err error
	replaced := d.outsideCtx(r.Context(), func(ctx context.Context) {
		status, body, err = d.inventory.call(ctx, http.MethodGet, merchantPrefix+url.PathEscape(q.Get("merchant")), nil, "")
		if failed(status, err) {
			d.faults.report("quote", status, err)
		}
	})
	// The fee below is read from the orders as they are now.
	if replaced != nil || failed(status, err) {
		return inventoryUnavailable()
	}
	if status != http.StatusOK {
		return notFound()
	}
	var response struct {
		Merchant Merchant `json:"merchant"`
	}
	if json.Unmarshal(body, &response) != nil || response.Merchant.ID == "" {
		d.faults.report("quote", status, nil)
		return inventoryUnavailable()
	}
	fee, reason := d.fee(subject, response.Merchant)
	return result{status: http.StatusOK, body: map[string]any{"merchant": response.Merchant.ID, "delivery_fee_sen": fee, "free_delivery": reason != nil, "reason": reason}}
}
