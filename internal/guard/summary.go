// Refusals no control decides (ingress, canonical path, route, overload)
// counted per minute instead of recorded one by one, as the gateway's
// audit.ingress_summary does: a flood of them costs a counter, not a durable
// record each. Control refusals (token, roles, rate, body) keep one record.

package guard

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

const (
	// summaryInterval keeps a flood to one record a minute while still
	// placing it in time to the minute.
	summaryInterval = time.Minute
	// summaryTop is how many of the busiest addresses one summary names.
	summaryTop = 16
	// summaryAddresses bounds the addresses counted per interval; refusals
	// from further addresses still count in their reason.
	summaryAddresses = 4096
)

// addressCount is how many refusals one client address had.
type addressCount struct {
	Address string `json:"address"`
	Count   uint64 `json:"count"`
}

// summary counts one interval's refusals by reason and client address.
type summary struct {
	mu        sync.Mutex
	since     time.Time
	reasons   map[string]uint64
	addresses map[string]uint64
}

// count adds one refusal of reason from address.
func (s *summary) count(reason, address string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reasons == nil {
		s.since = time.Now().UTC()
		s.reasons, s.addresses = map[string]uint64{}, map[string]uint64{}
	}
	s.reasons[reason]++
	if _, known := s.addresses[address]; known || len(s.addresses) < summaryAddresses {
		s.addresses[address]++
	}
}

// flush starts a new interval only once the current counts are accepted.
func (s *summary) flush(api string, accept func(*record) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reasons == nil {
		return
	}
	top := make([]addressCount, 0, len(s.addresses))
	for address, n := range s.addresses {
		top = append(top, addressCount{address, n})
	}
	slices.SortFunc(top, func(x, y addressCount) int {
		return cmp.Or(cmp.Compare(y.Count, x.Count), cmp.Compare(x.Address, y.Address))
	})
	r := record{Kind: kindSummary, API: api, First: s.since, Counts: s.reasons, Addresses: top[:min(len(top), summaryTop)]}
	if accept(&r) {
		s.reasons, s.addresses = nil, nil
	}
}

// total is the refusals counted since the last accepted summary.
func (s *summary) total() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var n uint64
	for _, count := range s.reasons {
		n += count
	}
	return n
}

// start hands the refusals to the log, whose shutdown writes the last summary, and
// begins the summaries before it.
func (g *Guard) start() {
	g.log.gathered = &g.refusals
	if g.log.producers.enter() {
		g.log.background.Go(g.summarise)
	}
}

// summarise writes a summary record every interval until the log stops.
func (g *Guard) summarise() {
	defer g.log.producers.leave()
	ticker := time.NewTicker(summaryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			g.refusals.flush(g.api, func(r *record) bool {
				return g.log.enqueue(r, false, nil, new(turn))
			})
		case <-g.log.producers.closed:
			return
		}
	}
}
