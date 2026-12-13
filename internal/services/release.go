// Orders stock compensation releases reservations and retries unconfirmed releases.

package services

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	retryBatch      = 32
	cleanupTimeout  = 3 * time.Second
	maxReleaseDelay = 30 * time.Second
	// releaseWorkers bounds the releases of one turn in flight at once.
	releaseWorkers = 8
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
	var answer []byte
	d.outside(detached, func() {
		for range 2 {
			code, data, err := d.inventory.call(cleanup, "DELETE", "/internal/reservations/"+key, nil, key)
			// A 409 says the delivery consumed the stock before the release.
			if err == nil && (code == http.StatusOK || code == http.StatusConflict) {
				status = code
				answer = data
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
	if payment, found := d.refunds[key]; found && status == http.StatusOK && releasedHold(answer) {
		d.wallets[payment.customer] += payment.amount
	}
	delete(d.refunds, key)
	delete(d.pendingRelease, key)
	return true
}

// releasedHold reports that Inventory released a held reservation. Inventory
// also answers 200 for a key it no longer knows, whose stock a lost commit
// answer may have consumed.
func releasedHold(data []byte) bool {
	var answer struct {
		Held bool `json:"held"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return false
	}
	return answer.Held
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

// pend queues key for the compensation worker, starting it when idle. No
// maximum: each entry is one reservation Inventory may still hold.
func (d *orders) pend(key string) {
	// A key that pends, new or failed, joins the snapshot turns take keys from, so it waits no longer than the keys
	// before it; a failed key left for the next refill would starve while arrivals keep the snapshot full.
	if len(d.queue) > 0 {
		d.queue = append(d.queue, key)
	}
	d.pendingRelease[key] = true
	if !d.retrying && !d.stopped() {
		d.retrying = true
		d.workers.Go(d.retry)
	}
}

// retry gives pending releases each a turn whose releases run concurrently,
// at most releaseWorkers at once, draining successful batches without delay
// and backing off after a failed or already-in-flight turn, stopping when no
// keys remain or Orders closes.
func (d *orders) retry() {
	delay := time.Second
	for {
		if d.stopped() {
			return
		}
		settled, tried, pending := true, false, false
		var epoch int
		var turn []string
		d.locked(func() {
			epoch = d.epoch
			turn = d.turn()
		})
		var group sync.WaitGroup
		slots := make(chan struct{}, releaseWorkers)
		for _, key := range turn {
			slots <- struct{}{}
			group.Go(func() {
				defer func() { <-slots }()
				d.locked(func() {
					if d.stopped() || d.epoch != epoch || d.releasing[key] {
						return
					}
					tried = true
					if !d.release(context.Background(), key, time.Now().Add(cleanupTimeout)) {
						settled = false
					}
				})
			})
		}
		group.Wait()
		d.locked(func() {
			pending = len(d.pendingRelease) > 0
			d.retrying = pending && !d.stopped()
		})
		if d.stopped() || !pending {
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

// stopped reports whether Orders is closing, so close waits for at most releaseWorkers releases.
func (d *orders) stopped() bool {
	select {
	case <-d.stop:
		return true
	default:
		return false
	}
}

// turn takes the next batch of pending release keys from a sorted snapshot
// refilled when empty, starting after the last key tried, so a reservation
// Inventory keeps refusing never holds back the rest.
func (d *orders) turn() []string {
	if len(d.queue) == 0 {
		keys := slices.Sorted(maps.Keys(d.pendingRelease))
		start, found := slices.BinarySearch(keys, d.resume)
		if found {
			start++
		}
		d.queue = slices.Concat(keys[start:], keys[:start])
	}
	turn := []string{}
	for len(turn) < retryBatch && len(d.queue) > 0 {
		key := d.queue[0]
		d.queue = d.queue[1:]
		if d.pendingRelease[key] {
			turn = append(turn, key)
		}
	}
	if len(turn) > 0 {
		d.resume = turn[len(turn)-1]
	}
	return turn
}
