// The compensation worker: retries each unconfirmed release when it is due,
// on its own backoff, so a release Inventory keeps refusing or holds open
// never delays the others.

package services

import (
	"container/heap"
	"context"
	"fmt"
	"sync"
	"time"
)

func (d *orders) pend(key string) {
	d.pendAt(key, time.Now())
}

// pendAt marks key pending and queues a try of it at due unless one is
// already queued, starting the compensation worker when idle. No maximum:
// each entry is one reservation Inventory may still hold.
func (d *orders) pendAt(key string, due time.Time) {
	state := d.pendingRelease[key]
	if state.due.IsZero() {
		state.due = due
		heap.Push(&d.queue, try{key, state.due})
	}
	d.pendingRelease[key] = state
	d.signal()
	if !d.retrying && !d.stopped() {
		d.retrying = true
		d.workers.Go(d.retry)
	}
}

// retry tries each pending release when it is due, at most releaseWorkers at
// once, and backs off each failed key alone, stopping when no release is
// queued or under way, or when Orders closes. An idle worker waits at least
// releaseTick unless a new release or a free slot wakes it.
func (d *orders) retry() {
	var group sync.WaitGroup
	defer group.Wait()
	running := 0
	for {
		var key string
		var wait time.Duration
		var epoch int
		done := false
		d.locked(func() {
			epoch = d.epoch
			queued := false
			if running < releaseWorkers {
				key, wait, queued = d.take(time.Now())
			}
			done = d.stopped() || !queued && running == 0
			if done {
				d.retrying = false
				return
			}
			if key != "" {
				running++
			}
		})
		if done {
			return
		}
		if key == "" {
			d.idle(max(wait, releaseTick))
			continue
		}
		group.Go(func() {
			full := false
			d.locked(func() {
				d.attempt(key, epoch)
				full = running == releaseWorkers
				running--
			})
			// Only a worker that waits for a free slot needs the wake: an idle one wakes by its own timer.
			if full {
				d.signal()
			}
		})
	}
}

// take takes the queued try due first. queued is false when no try is
// queued; a positive wait says the first is not due yet.
func (d *orders) take(now time.Time) (key string, wait time.Duration, queued bool) {
	for d.queue.Len() > 0 {
		first := d.queue[0]
		state, pending := d.pendingRelease[first.key]
		// A try whose key was released or queued again since is stale.
		if !pending || !state.due.Equal(first.due) {
			heap.Pop(&d.queue)
			continue
		}
		if first.due.After(now) {
			return "", first.due.Sub(now), true
		}
		heap.Pop(&d.queue)
		state.due = time.Time{}
		d.pendingRelease[first.key] = state
		return first.key, 0, true
	}
	return "", 0, false
}

// idle waits for a signal, the end of wait when it is positive, or close.
func (d *orders) idle(wait time.Duration) {
	var due <-chan time.Time
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		due = timer.C
	}
	select {
	case <-d.stop:
	case <-d.wake:
	case <-due:
	}
}

// signal wakes the compensation worker without blocking: one held signal is enough.
func (d *orders) signal() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// attempt tries key's release unless a reset or a request took the key over.
// On no answer, attempt queues the next try once, after the key's doubled
// delay.
func (d *orders) attempt(key string, epoch int) {
	if d.stopped() || d.epoch != epoch || d.releasing[key] {
		return
	}
	// A request can release the key after take and before this turn of the lock.
	if _, pending := d.pendingRelease[key]; !pending {
		return
	}
	if d.drop(context.Background(), key, time.Now().Add(cleanupTimeout)) != unconfirmed || d.epoch != epoch {
		return
	}
	state := d.pendingRelease[key]
	state.delay = min(max(2*state.delay, time.Second), maxReleaseDelay)
	state.due = time.Now().Add(state.delay)
	d.pendingRelease[key] = state
	heap.Push(&d.queue, try{key, state.due})
	// The worker can sleep toward a later try, so wake it for this earlier one.
	if d.queue[0].key == key && d.queue[0].due.Equal(state.due) {
		d.signal()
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

// backoff is a pending release's retry state: the delay after its last
// failed try, and when its queued try is due, zero while none is queued.
type backoff struct {
	delay time.Duration
	due   time.Time
}

type try struct {
	key string
	due time.Time
}

// tries orders the queued tries by due time, earliest first (container/heap).
type tries []try

func (q tries) Len() int           { return len(q) }
func (q tries) Less(i, j int) bool { return q[i].due.Before(q[j].due) }
func (q tries) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *tries) Push(x any) {
	entry, ok := x.(try)
	if !ok {
		panic(fmt.Sprintf("a release queue holds tries, not %T", x))
	}
	*q = append(*q, entry)
}
func (q *tries) Pop() any {
	old := *q
	last := old[len(old)-1]
	*q = old[:len(old)-1]
	return last
}
