// The weighted sliding-window rate limit of one API process: counters per
// operation and key (account or client address), the gateway's admission
// rule and table bound, and a clock that wall-clock steps do not move.

package guard

import (
	"slices"
	"sync"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

const (
	// maxCounters bounds the table as the gateway's default rate_counters
	// does; a full table of live counters refuses new keys instead of
	// forgetting admitted requests.
	maxCounters = policy.DefaultRateCounters
	// sweepEvery admissions, up to sweepEvery counters whose estimate is zero
	// are removed: often enough that expired counters never fill the table,
	// and bounded so a burst that expired together never stalls one request.
	sweepEvery = 1024
)

// counterKey is one quota: an operation and the account or address counted.
type counterKey struct{ operation, key string }

// counter holds the requests admitted in the current bucket and the one
// before it; buckets are window milliseconds long, anchored at the epoch.
type counter struct {
	window, bucket, current, previous int64
	key                               counterKey
	index                             int // position in the expiry heap
}

// removable is when both buckets have ended, so the estimate is zero.
func (c *counter) removable() int64 { return (c.bucket + 2) * c.window }

// roll moves the counter to the bucket containing now.
func (c *counter) roll(now int64) {
	bucket := now / c.window
	switch {
	case bucket == c.bucket+1:
		c.previous, c.current = c.current, 0
	case bucket > c.bucket+1:
		c.previous, c.current = 0, 0
	}
	c.bucket = max(c.bucket, bucket)
}

// usage is the weighted count times the window, so admission is exact
// integer arithmetic.
func (c *counter) usage(now int64) int64 {
	elapsed := max(now-c.bucket*c.window, 0)
	return c.current*c.window + c.previous*(c.window-elapsed)
}

// wait is how many milliseconds after now the next request on this counter
// is admitted under a limit of count, with nothing else counted meanwhile
// (the gateway's arithmetic). Admission needs usage <= (count-1)*window.
func (c *counter) wait(now, count int64) int64 {
	allowed := (count - 1) * c.window
	start := c.bucket * c.window
	if c.current*c.window <= allowed {
		if c.previous == 0 {
			return 0
		}
		offset := c.window - (allowed-c.current*c.window)/c.previous
		return max(start+offset-now, 0)
	}
	offset := c.window - allowed/c.current
	return start + c.window + offset - now
}

// expiry orders counters by removable time as a typed min-heap.
type expiry []*counter

func (q expiry) swap(i, j int) {
	q[i], q[j] = q[j], q[i]
	q[i].index, q[j].index = i, j
}

func (q *expiry) push(c *counter) {
	c.index = len(*q)
	*q = append(*q, c)
	q.up(c.index)
}

func (q *expiry) pop() *counter {
	old := *q
	top := old[0]
	last := len(old) - 1
	q.swap(0, last)
	*q = slices.Delete(old, last, len(old))
	if len(*q) > 0 {
		q.down(0)
	}
	return top
}

func (q expiry) fix(i int) {
	if !q.down(i) {
		q.up(i)
	}
}

func (q expiry) up(i int) {
	for i > 0 {
		parent := (i - 1) / 2
		if q[i].removable() >= q[parent].removable() {
			break
		}
		q.swap(i, parent)
		i = parent
	}
}

func (q expiry) down(i int) bool {
	start := i
	for {
		left := 2*i + 1
		if left >= len(q) {
			break
		}
		smallest := left
		if right := left + 1; right < len(q) && q[right].removable() < q[left].removable() {
			smallest = right
		}
		if q[i].removable() <= q[smallest].removable() {
			break
		}
		q.swap(i, smallest)
		i = smallest
	}
	return i > start
}

// verdict is a rate decision.
type verdict int

const (
	admitted verdict = iota
	exceeded
	full
)

// limiter makes each check and increment one atomic decision.
type limiter struct {
	mu         sync.Mutex
	counters   map[counterKey]*counter
	queue      expiry
	admissions int
	anchor     time.Time
}

func newLimiter() *limiter {
	return &limiter{counters: map[counterKey]*counter{}, anchor: time.Now()}
}

// now is Unix milliseconds: the wall clock at start plus monotonic time since.
func (l *limiter) now() int64 {
	return l.anchor.UnixMilli() + time.Since(l.anchor).Milliseconds()
}

// admit applies the rule at now (Unix milliseconds): with C admitted in the
// current bucket, P in the previous one and offset d into the current bucket,
// a request is admitted when C + P*(W-d)/W + 1 <= N; only an admitted request
// is counted. A refusal also returns the whole seconds, at least one, until
// the key admits again (RFC 9110 section 10.2.3).
func (l *limiter) admit(key counterKey, count int, window time.Duration, now int64) (verdict, int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := window.Milliseconds()
	c := l.counters[key]
	if c == nil {
		if len(l.counters) >= maxCounters {
			l.sweep(now, sweepEvery)
		}
		if len(l.counters) >= maxCounters {
			return full, 1
		}
		c = &counter{window: w, bucket: now / w, key: key}
		l.counters[key] = c
		l.queue.push(c)
	}
	removable := c.removable()
	c.roll(now)
	if c.removable() != removable {
		l.queue.fix(c.index)
	}
	if c.usage(now)+w > int64(count)*w {
		wait := c.wait(now, int64(count))
		unit := time.Second.Milliseconds()
		return exceeded, max((wait+unit-1)/unit, 1)
	}
	c.current++
	l.admissions++
	if l.admissions%sweepEvery == 0 {
		l.sweep(now, sweepEvery)
	}
	return admitted, 0
}

// size is the number of counters held.
func (l *limiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.counters)
}

// sweep removes up to budget counters whose estimate is zero, visiting only
// those; the heap is ordered by removable time, so stopping early is safe.
func (l *limiter) sweep(now int64, budget int) {
	for ; budget > 0 && len(l.queue) > 0 && l.queue[0].removable() <= now; budget-- {
		c := l.queue.pop()
		delete(l.counters, c.key)
	}
}
