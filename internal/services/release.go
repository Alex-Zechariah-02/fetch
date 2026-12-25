// Orders stock compensation: releases reservations at Inventory, settles them at
// reset, and lists the ones the data still owns.

package services

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"time"
)

const (
	cleanupTimeout  = 3 * time.Second
	maxReleaseDelay = 30 * time.Second
	// releaseWorkers bounds the compensation releases in flight at once. Each
	// expired checkout costs one release, so fewer let held stock outgrow the
	// releases and refuse checkouts with CPU to spare (64 did).
	releaseWorkers = 256
	// releaseTick is the shortest wait of an idle compensation worker.
	// Releases that fall due within it start together, so a paced batch costs
	// one wake per tick, not one per release.
	releaseTick = 100 * time.Millisecond
	// releaseCalls is how often one try calls Inventory before the backoff
	// wait: a lost answer or one 503 is asked again at once, so the first
	// wait does not hold the stock and the refund.
	releaseCalls = 2
)

// Each release in flight can keep its connection, so the build stops when
// the pool is smaller.
const _ = uint(idleCalls - releaseWorkers)

// outcome is how a release ended. Inventory answered, another release or a reset had the key, or no answer came.
type outcome int

const (
	settled outcome = iota
	skipped
	unconfirmed
)

type refund struct {
	customer string
	amount   int64
}

// owed is the refund an ended order owes its customer: the wallet payment's
// customer and total, or false for cash.
func owed(order Order) (refund, bool) {
	if order.Payment != paymentWallet {
		return refund{}, false
	}
	return refund{order.Customer, order.Total}, true
}

// credit pays a refund into the customer's wallet.
func (d *orders) credit(payment refund) {
	d.wallets[payment.customer] += payment.amount
}

// reconcile names this process until Inventory answers, so Inventory can
// release the reservations its former processes no longer own.
func (d *orders) reconcile() {
	body, err := json.Marshal(ownerClaim{Owner: d.owner})
	if err != nil {
		return
	}
	delay := time.Second
	for {
		if d.stopped() {
			return
		}
		status, _, err := d.inventory.call(context.Background(), http.MethodPost, reconcilePath, body, "")
		if err == nil && status == http.StatusOK {
			return
		}
		d.faults.report("reconcile", status, err)
		select {
		case <-d.stop:
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, maxReleaseDelay)
	}
}

// release drops key's reservation and queues a retry when no answer came.
func (d *orders) release(ctx context.Context, key string, deadline time.Time) bool {
	result := d.drop(ctx, key, deadline)
	if result == unconfirmed {
		d.pend(key)
	}
	return result == settled
}

// drop asks Inventory to release key's reservation and settles its refund on
// an answer. drop queues no retry.
func (d *orders) drop(ctx context.Context, key string, deadline time.Time) outcome {
	if d.releasing[key] {
		return skipped
	}
	// Compensation survives caller cancellation and uses one stable identity.
	detached := context.WithoutCancel(ctx)
	cleanup, cancel := context.WithDeadline(detached, deadline)
	defer cancel()
	d.releasing[key] = true
	status := 0
	var answer []byte
	replaced := d.outsideCtx(detached, func(context.Context) {
		for range releaseCalls {
			code, data, err := d.inventory.call(cleanup, "DELETE", reservationPrefix+key, nil, key)
			// A 409 says the delivery consumed the stock before the release.
			if err == nil && (code == http.StatusOK || code == http.StatusConflict) {
				status = code
				answer = data
				return
			}
			d.faults.report("release", code, err)
			if cleanup.Err() != nil {
				return
			}
		}
	})
	if replaced != nil {
		if status != 0 {
			return settled
		}
		return skipped
	}
	delete(d.releasing, key)
	if status == 0 {
		return unconfirmed
	}
	if status == http.StatusOK {
		refundDue, readable := releaseAnswer(answer)
		if !readable {
			d.faults.report("release", status, nil)
			return unconfirmed
		}
		if payment, found := d.refunds[key]; found && refundDue {
			d.credit(payment)
		}
	}
	delete(d.refunds, key)
	delete(d.pendingRelease, key)
	return settled
}

// releaseAnswer reads Inventory's release answer. readable is false when the
// body is not JSON, or when held or known is missing or not a boolean.
// refund is true when held is true, or when held and known are both false:
// known false means Inventory has no record that the delivery consumed the
// stock, and the order at Orders never reached delivered.
func releaseAnswer(data []byte) (refund, readable bool) {
	var answer struct {
		Held  *bool `json:"held"`
		Known *bool `json:"known"`
	}
	if err := json.Unmarshal(data, &answer); err != nil || answer.Held == nil || answer.Known == nil {
		return false, false
	}
	return *answer.Held || !*answer.Known, true
}

// retire waits for the deliveries being recorded and holds off new ones until
// restart has replaced the orders.
func (d *orders) retire() { d.retirement.Lock() }

// restart restores the seed and settles the reservations of the old orders.
// The settling waits on Inventory, so the retirement lock is free before it.
func (d *orders) restart(ctx context.Context, deadline time.Time) {
	owned := d.owned()
	d.reset()
	d.retirement.Unlock()
	d.settle(ctx, owned, deadline)
}

// settle shares one deadline across the releases so a reset can answer when
// Inventory is down, leaving unconfirmed keys for the compensation worker.
func (d *orders) settle(ctx context.Context, keys []string, deadline time.Time) {
	for _, key := range keys {
		if !time.Now().Before(deadline) {
			d.pend(key)
			continue
		}
		d.release(ctx, key, deadline)
	}
}

// owned lists the reservation keys the data still owns at Inventory, sorted.
func (d *orders) owned() []string {
	keys := slices.Collect(maps.Keys(d.pendingRelease))
	keys = slices.AppendSeq(keys, maps.Keys(d.releasing))
	for _, order := range d.list {
		if key := d.reservations[order.ID]; key != "" && holdsStock(order.Status) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}
