// Orders stock compensation releases reservations and retries unconfirmed releases.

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
	retryBatch      = 32
	cleanupTimeout  = 3 * time.Second
	maxReleaseDelay = 30 * time.Second
)

type refund struct {
	customer string
	amount   int64
}

// reconcile names this process until Inventory answers, so Inventory can
// release the reservations its former processes no longer own.
func (d *orders) reconcile() {
	body, err := json.Marshal(struct {
		Owner string `json:"owner"`
	}{Owner: d.owner})
	if err != nil {
		return
	}
	delay := time.Second
	for {
		if d.stopped() {
			return
		}
		status, _, err := d.inventory.call(context.Background(), http.MethodPost, "/internal/reservations/reconcile", body, "")
		if err == nil && status == http.StatusOK {
			return
		}
		select {
		case <-d.stop:
			return
		case <-time.After(delay):
		}
		delay = min(2*delay, maxReleaseDelay)
	}
}

func (d *orders) release(ctx context.Context, key string, deadline time.Time) bool {
	if d.releasing[key] {
		return false
	}
	// Compensation survives caller cancellation and uses one stable identity.
	detached := context.WithoutCancel(ctx)
	cleanup, cancel := context.WithDeadline(detached, deadline)
	defer cancel()
	d.releasing[key] = true
	epoch := d.epoch
	status := 0
	d.outside(detached, func() {
		for range 2 {
			code, _, err := d.inventory.call(cleanup, "DELETE", "/internal/reservations/"+key, nil, key)
			// A 409 says the delivery consumed the stock before the release.
			if err == nil && (code == http.StatusOK || code == http.StatusConflict) {
				status = code
				return
			}
			if cleanup.Err() != nil {
				return
			}
		}
	})
	if d.epoch != epoch {
		return status != 0
	}
	delete(d.releasing, key)
	if status == 0 {
		d.pend(key)
		return false
	}
	if payment, found := d.refunds[key]; found && status == http.StatusOK {
		d.wallets[payment.customer] += payment.amount
	}
	delete(d.refunds, key)
	delete(d.pendingRelease, key)
	return true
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

// pend queues key for the compensation worker, starting it when idle. No
// maximum: each entry is one reservation Inventory may still hold.
func (d *orders) pend(key string) {
	d.pendingRelease[key] = true
	if !d.retrying {
		d.retrying = true
		d.workers.Go(d.retry)
	}
}

// retry gives pending releases each a turn, draining successful batches
// without delay and backing off after a failed or already-in-flight turn,
// stopping when no keys remain or Orders closes.
func (d *orders) retry() {
	delay := time.Second
	for {
		if d.stopped() {
			return
		}
		settled, tried, pending := true, false, false
		d.locked(func() {
			epoch := d.epoch
			turn := d.turn()
			for _, key := range turn {
				if d.stopped() {
					d.retrying = false
					return
				}
				if d.epoch != epoch {
					break
				}
				if d.releasing[key] {
					continue
				}
				tried = true
				if !d.release(context.Background(), key, time.Now().Add(cleanupTimeout)) {
					settled = false
				}
			}
			pending = len(d.pendingRelease) > 0
			d.retrying = pending
		})
		if !pending {
			return
		}
		if settled && tried {
			delay = time.Second
			continue
		}
		select {
		case <-d.stop:
			return
		case <-time.After(delay):
		}
		if !settled {
			delay = min(2*delay, maxReleaseDelay)
		}
	}
}

// stopped reports whether Orders is closing, so close waits for one release at most.
func (d *orders) stopped() bool {
	select {
	case <-d.stop:
		return true
	default:
		return false
	}
}

// turn picks the next batch after the last key tried, so a reservation
// Inventory keeps refusing never holds back the rest.
func (d *orders) turn() []string {
	keys := slices.Sorted(maps.Keys(d.pendingRelease))
	start, found := slices.BinarySearch(keys, d.resume)
	if found {
		start++
	}
	turn := slices.Concat(keys[start:], keys[:start])[:min(len(keys), retryBatch)]
	if len(turn) > 0 {
		d.resume = turn[len(turn)-1]
	}
	return turn
}
