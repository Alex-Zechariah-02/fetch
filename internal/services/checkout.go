// Checkout for the Orders API: request checks, stock reservation through
// Inventory and the idempotent placing of an order.

package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

func inventoryUnavailable() result {
	return failure(http.StatusServiceUnavailable, "inventory_unavailable", "Inventory could not confirm this request. Check the order before trying again.", "")
}

func (d *orders) create(r *http.Request, body []byte) result {
	subject := r.Header.Get(policy.SubjectHeader)
	if _, found := d.wallets[subject]; !found || !hasRole(r, "CUSTOMER") {
		return notFound()
	}
	values := r.Header.Values("Idempotency-Key")
	// One key names one checkout: with two, which one counts would be a guess.
	if len(values) > 1 || len(values) == 1 && !idempotencyKey(values[0]) {
		return failure(http.StatusBadRequest, "invalid_request", fmt.Sprintf("Use an idempotency key of %d to %d letters, digits, underscores or hyphens.", minKey, maxKey), "Idempotency-Key")
	}
	key := r.Header.Get("Idempotency-Key")
	scope := subject + ":" + key
	digest := sha256.Sum256(body)
	// A key is placed once: a request that arrives while its key is being
	// placed waits for that placement and then replays its answer.
	for key != "" {
		if previous, found := d.idempotency[scope]; found {
			if previous.digest != digest {
				return failure(http.StatusConflict, "idempotency_conflict", "This checkout key was used for a different order.", "")
			}
			return result{status: previous.status, encoded: previous.body}
		}
		placed, busy := d.placing[scope]
		if !busy {
			break
		}
		replaced := d.outsideCtx(r.Context(), func(ctx context.Context) {
			select {
			case <-placed:
			case <-ctx.Done():
			}
		})
		if r.Context().Err() != nil {
			return failure(499, "request_cancelled", "The caller cancelled the request before the order was placed.", "")
		}
		if replaced != nil {
			return inventoryUnavailable()
		}
	}
	if key == "" {
		return d.place(r, body, checkout{})
	}
	if !d.room(len(scope)+1, time.Now()) {
		return checkoutBusy()
	}
	placed := make(chan struct{})
	d.placing[scope] = placed
	defer func() {
		if d.placing[scope] == placed {
			delete(d.placing, scope)
		}
		close(placed)
	}()
	keyed := checkout{scope, digest}
	epoch := d.epoch
	res := d.place(r, body, keyed)
	if d.epoch == epoch && res.status != http.StatusCreated && res.status < http.StatusInternalServerError {
		return d.remember(keyed, res)
	}
	return res
}

// priceChanged refuses a checkout whose agreed total is not the order's: it
// names the total to agree to, and nothing is charged.
func priceChanged(total int64) result {
	return result{status: http.StatusConflict, body: struct {
		apiError
		Total int64 `json:"total_sen"`
	}{apiError{"price_changed", fmt.Sprintf("This order now costs RM %d.%02d.", total/100, total%100), "total_sen"}, total}}
}

type checkout struct {
	scope  string
	digest [32]byte
}

func checkoutBusy() result {
	return failure(http.StatusServiceUnavailable, "checkout_busy", "Too many recent checkouts are held. Try again later.", "")
}

func (d *orders) room(size int, now time.Time) bool {
	if size > d.recent.maxBytes {
		return false
	}
	for _, old := range d.recent.expire(now, size) {
		delete(d.idempotency, old)
	}
	return !d.recent.full() && d.recent.bytes+size <= d.recent.maxBytes
}

func (d *orders) remember(keyed checkout, res result) result {
	if keyed.scope == "" {
		return res
	}
	encoded, err := res.encode()
	if err != nil {
		return failure(http.StatusInternalServerError, "internal_error", "The service could not form its answer.", "")
	}
	size := len(encoded) + len(keyed.scope)
	now := time.Now()
	if !d.room(size, now) {
		return checkoutBusy()
	}
	d.idempotency[keyed.scope] = savedOrderResult{keyed.digest, res.status, encoded}
	for _, old := range d.recent.add(keyed.scope, size, now) {
		delete(d.idempotency, old)
	}
	res.encoded = encoded
	return res
}

// errReplaced reports a reset that replaced the data during an outside call.
var errReplaced = errors.New("a reset replaced the data")

// outsideCtx runs call outside the lock and returns errReplaced when a reset
// replaced the data while the call ran.
func (d *orders) outsideCtx(ctx context.Context, call func(context.Context)) error {
	epoch := d.epoch
	d.outside(ctx, call)
	if d.epoch != epoch {
		return errReplaced
	}
	return nil
}

func (d *orders) place(r *http.Request, body []byte, keyed checkout) result {
	var request orderRequest
	if rejected := decodeBody(r, body, orderBody, &request); rejected != nil {
		return *rejected
	}
	if !validOrderRequest(request) {
		return failure(http.StatusBadRequest, "invalid_request", "Check the items, delivery address, payment choice and total.", "")
	}
	subject := r.Header.Get(policy.SubjectHeader)
	// Each attempt reserves under its own identity: a failed attempt's
	// reservation is released and its identity stays refused in Inventory
	// (so a delayed request cannot reserve again), and a retry with the same
	// checkout key must still be able to reserve.
	hash := sha256.Sum256([]byte(subject + ":" + r.Header.Get("Idempotency-Key") + ":" + randomID()))
	reservationKey := hex.EncodeToString(hash[:])
	data, err := json.Marshal(purchase{request.Merchant, request.Items})
	if err != nil {
		return failure(http.StatusInternalServerError, "internal_error", "The service could not form its request.", "")
	}
	var status int
	var reply []byte
	replaced := d.outsideCtx(r.Context(), func(ctx context.Context) {
		status, reply, err = d.inventory.call(ctx, "POST", reservationsPath, data, reservationKey)
		if failed(status, err) {
			d.faults.report("reserve", status, err)
		}
	})
	// Everything below reads the wallet, the orders and the next order
	// number as they are now. After a reset the order is not placed.
	if replaced != nil || failed(status, err) {
		d.release(r.Context(), reservationKey, time.Now().Add(cleanupTimeout))
		return inventoryUnavailable()
	}
	if status != http.StatusOK {
		var problem apiError
		if json.Unmarshal(reply, &problem) != nil || problem.Error == "" {
			d.faults.report("reserve", status, nil)
			return inventoryUnavailable()
		}
		// Inventory refuses until this process's reconciliation names it the owner.
		if status == http.StatusConflict && problem.Error == ownerReplaced {
			d.faults.report("reserve", status, nil)
			return inventoryUnavailable()
		}
		return result{status: status, body: problem}
	}
	var reserved reservationResult
	decoded := json.Unmarshal(reply, &reserved)
	subtotal, matched := priced(request.Items, reserved.Items)
	if decoded != nil || reserved.Merchant.ID != request.Merchant || !matched {
		d.faults.report("reserve", status, nil)
		d.release(r.Context(), reservationKey, time.Now().Add(cleanupTimeout))
		return inventoryUnavailable()
	}
	reserved.Subtotal = subtotal
	res := d.record(r, request, reserved, reservationKey, keyed)
	if res.status != http.StatusCreated {
		d.release(r.Context(), reservationKey, time.Now().Add(cleanupTimeout))
	}
	return res
}

func (d *orders) record(r *http.Request, request orderRequest, reserved reservationResult, key string, keyed checkout) result {
	if len(d.list)+1 >= d.seeded+2*d.retention() {
		replaced := d.outsideCtx(r.Context(), func(context.Context) { d.retirement.Lock() })
		defer d.retirement.Unlock()
		if replaced != nil {
			return inventoryUnavailable()
		}
	}
	subject := r.Header.Get(policy.SubjectHeader)
	fee, _ := d.fee(subject, reserved.Merchant)
	total := reserved.Subtotal + fee
	if request.Total != nil && *request.Total != total {
		return priceChanged(total)
	}
	if request.Payment == paymentWallet && d.wallets[subject] < total {
		return failure(http.StatusConflict, "insufficient_wallet", "Your Fetch wallet balance is too low for this order.", "payment")
	}
	now := time.Now().UTC()
	created := Order{ID: orderID(d.next), Customer: subject, Merchant: request.Merchant, MerchantName: reserved.Merchant.Name, Items: reserved.Items, Subtotal: reserved.Subtotal, DeliveryFee: fee, Total: total, Payment: request.Payment, Address: request.Address, Note: request.Note, Status: orderPlaced, Timeline: []TimelineEntry{{orderPlaced, now}}, CreatedAt: now}
	res := d.remember(keyed, result{status: http.StatusCreated, body: map[string]any{"order": created}, effect: "created " + created.ID})
	if res.status != http.StatusCreated {
		return res
	}
	if request.Payment == paymentWallet {
		d.wallets[subject] -= total
	}
	d.list = append(d.list, created)
	d.index[created.ID] = len(d.list) - 1
	if martOrder(created) {
		d.martOrders[subject]++
	}
	d.next++
	d.reservations[created.ID] = key
	d.trim()
	return res
}

// Shared order and address bounds matching the policy's checkout schema.
const (
	maxItems    = 20
	maxQuantity = 50
	idLen       = 7
	maxNote     = 200
	maxLine     = 100
	postcodeLen = 5
	maxCity     = 40
	// maxTotal is twice the dearest items, so any delivery fee fits.
	maxTotal = 2 * maxItems * maxQuantity * maxPrice
)

// validOrderRequest bounds every field, so a stored order and its receipt
// stay small: IDs have idLen characters (MER-001), a postcode postcodeLen; at
// most maxItems lines of at most maxQuantity units keep the subtotal far
// inside an int64.
func validOrderRequest(request orderRequest) bool {
	accepted := states()
	if !length(request.Merchant, idLen, idLen) ||
		len(request.Items) < 1 || len(request.Items) > maxItems ||
		!length(request.Note, 0, maxNote) ||
		!length(request.Address.Line1, 1, maxLine) ||
		!length(request.Address.Line2, 0, maxLine) ||
		!length(request.Address.Postcode, postcodeLen, postcodeLen) ||
		!length(request.Address.City, 1, maxCity) ||
		!slices.Contains(accepted[:], request.Address.State) ||
		!slices.Contains(payments(), request.Payment) ||
		request.Total != nil && (*request.Total < 1 || *request.Total > maxTotal) {
		return false
	}
	for _, line := range request.Items {
		if !length(line.Item, idLen, idLen) || line.Quantity < 1 || line.Quantity > maxQuantity {
			return false
		}
	}
	return true
}
