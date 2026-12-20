// Inventory's release records: the release of a reservation, the record each
// release leaves, and the records a reset keeps.

package services

import (
	"net/http"
	"time"
)

// tomb is the origin of a release record; zero means there is no record.
type tomb uint8

const (
	// tombFreed is left by a release that found the reservation held and freed it.
	tombFreed tomb = iota + 1
	// tombClaimed is left when a reconcile releases another Orders owner's hold.
	tombClaimed
	// tombBlind is left by a release that found no record of the key.
	tombBlind
)

func (d *inventory) release(key string) result {
	if !idempotencyKey(key) {
		return failure(http.StatusBadRequest, "invalid_request", "A valid reservation identity is required.", "")
	}
	entry, found := d.reservations[key]
	if found && entry.state == reservationCommitted {
		return failure(http.StatusConflict, "invalid_transition", "This reservation was already consumed.", "")
	}
	if found && entry.state == reservationReleased {
		return result{status: http.StatusOK, body: map[string]any{
			"released": true,
			"held":     entry.tomb == tombFreed,
			"known":    entry.tomb != tombBlind,
		}}
	}
	wasHeld := found && entry.state == reservationHeld
	if wasHeld {
		for _, line := range entry.stocked {
			line.stock.Reserved -= line.quantity
		}
	}
	// A release may arrive before a timed-out prepare. Keep a tombstone so
	// that delayed request cannot reserve orphaned stock afterwards.
	entry.tomb = tombBlind
	if wasHeld {
		entry.tomb = tombFreed
	}
	entry.state = reservationReleased
	d.reservations[key] = entry
	if wasHeld {
		d.leaveHeld(key, entry)
	} else if !found {
		// A tombstone joins the same bounded memory as a completed reservation.
		for _, old := range d.recent.add(key, reservationSize(0), time.Now()) {
			delete(d.reservations, old)
		}
	}
	return result{status: http.StatusOK, body: map[string]any{
		"released": true,
		"held":     entry.tomb == tombFreed,
		"known":    entry.tomb != tombBlind,
	}}
}

// tombstones keeps each remembered release tombstone, with its arrival time, so a prepare delayed past a reset still finds it.
// A reservation the reset finds held is released by the reset: it becomes a tombstone that freed its hold, so a later
// release answers held and Orders refunds what it owes. It joins the bounded key memory as any tombstone does, so
// repeated holds and resets forget the oldest tombstones once they are older than releaseWindow.
// It also keeps each committed reservation's record, so a release after a reset still answers 409.
func (d *inventory) tombstones() (map[string]reservation, arrivals) {
	kept := map[string]reservation{}
	recent := measured(d.measure, 0)
	recent.life = releaseWindow
	for _, arrival := range d.recent.keys[d.recent.head:] {
		entry, found := d.reservations[arrival.key]
		if !found || (entry.state != reservationReleased && entry.state != reservationCommitted) {
			continue
		}
		entry.stocked = nil
		kept[arrival.key] = entry
		recent.keys = append(recent.keys, arrival)
		recent.bytes += arrival.size
	}
	now := time.Now()
	for key, entry := range d.reservations {
		if entry.state != reservationHeld {
			continue
		}
		entry.state, entry.tomb, entry.stocked = reservationReleased, tombFreed, nil
		kept[key] = entry
		for _, old := range recent.add(key, reservationSize(len(entry.response.Items)), now) {
			delete(kept, old)
		}
	}
	return kept, recent
}
