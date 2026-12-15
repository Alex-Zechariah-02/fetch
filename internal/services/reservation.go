// Stock reservations for checkout: reserve, release, commit and reconcile.

package services

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

type Line struct {
	Item     string `json:"item"`
	Quantity int    `json:"quantity"`
}
type PricedLine struct {
	Item      string `json:"item"`
	Name      string `json:"name"`
	Quantity  int    `json:"quantity"`
	UnitPrice int64  `json:"unit_price_sen"`
}
type purchase struct {
	Merchant string `json:"merchant"`
	Items    []Line `json:"items"`
}
type reservationResult struct {
	Merchant Merchant     `json:"merchant"`
	Items    []PricedLine `json:"items"`
	Subtotal int64        `json:"subtotal_sen"`
}

// priced checks that Inventory priced exactly the lines ordered, in order,
// each at a unit price inside Inventory's own bounds, and returns their
// subtotal.
func priced(ordered []Line, reserved []PricedLine) (int64, bool) {
	if len(reserved) != len(ordered) {
		return 0, false
	}
	var subtotal int64
	for i, line := range reserved {
		if line.Item != ordered[i].Item || line.Quantity != ordered[i].Quantity || line.UnitPrice < minPrice || line.UnitPrice > maxPrice {
			return 0, false
		}
		subtotal += int64(line.Quantity) * line.UnitPrice
	}
	return subtotal, true
}

type reservationState uint8

const (
	reservationHeld reservationState = iota
	reservationCommitted
	reservationReleased
)

const (
	ownerHeader   = "X-Reservation-Owner"
	releaseWindow = time.Minute
	maxHeld       = 20000
)

type reservation struct {
	digest   [32]byte
	stocked  []stockedLine
	response reservationResult
	state    reservationState
	owner    string
	// freed: the release that made this tombstone returned held stock.
	freed bool
}

func validOwner(owner string) bool {
	if len(owner) != 32 {
		return false
	}
	for _, c := range owner {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// stockedLine pairs a matched stock item with the quantity a line reserves,
// so the item is found once and its Reserved rises after every line passes.
type stockedLine struct {
	stock     *stockItem
	available *int
	quantity  int
}

func (d *inventory) reserve(r *http.Request, body []byte) result {
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey(key) {
		return failure(http.StatusBadRequest, "invalid_request", "A valid idempotency key is required.", "Idempotency-Key")
	}
	values := r.Header.Values(ownerHeader)
	if len(values) != 1 || !validOwner(values[0]) {
		return failure(http.StatusBadRequest, "invalid_request", "A valid reservation owner is required.", ownerHeader)
	}
	owner := values[0]
	if d.owner != "" && owner != d.owner {
		return failure(http.StatusConflict, "owner_replaced", "Another Orders process owns the reservations.", "")
	}
	digest := sha256.Sum256(body)
	if previous, found := d.reservations[key]; found {
		if previous.digest != digest || previous.state == reservationReleased {
			return failure(http.StatusConflict, "idempotency_conflict", "That reservation identity is already used.", "")
		}
		return result{status: http.StatusOK, body: previous.response}
	}
	if d.held >= d.limit {
		return failure(http.StatusServiceUnavailable, "inventory_busy", "Inventory holds too many reservations. Try again later.", "")
	}
	var request purchase
	if rejected := decodeBody(r, body, orderBody, &request); rejected != nil {
		return *rejected
	}
	merchant, found := d.merchant(request.Merchant)
	if !found {
		return notFound()
	}
	if !merchant.Open {
		return failure(http.StatusUnprocessableEntity, "merchant_closed", "This merchant is closed.", "merchant")
	}
	// One to maxItems lines, the same bound the policy's checkout schema sets.
	if len(request.Items) < 1 || len(request.Items) > maxItems {
		return failure(http.StatusUnprocessableEntity, "invalid_change", fmt.Sprintf("Choose from 1 to %d items.", maxItems), "items")
	}
	response := reservationResult{Merchant: merchant, Items: []PricedLine{}}
	counts := map[string]int{}
	stocked := []stockedLine{}
	for i, line := range request.Items {
		field := fmt.Sprintf("items[%d].item", i)
		stock := d.item(line.Item)
		if stock == nil || !stock.Item.Available {
			return failure(http.StatusUnprocessableEntity, "item_unavailable", "This item is unavailable.", field)
		}
		if stock.Item.Merchant != request.Merchant {
			return failure(http.StatusUnprocessableEntity, "mixed_merchants", "Choose items from one merchant.", field)
		}
		// A line holds one to maxQuantity, as the policy's line schema allows.
		if line.Quantity < 1 || line.Quantity > maxQuantity {
			return failure(http.StatusUnprocessableEntity, "invalid_change", fmt.Sprintf("Choose a quantity from 1 to %d.", maxQuantity), fmt.Sprintf("items[%d].quantity", i))
		}
		counts[line.Item] += line.Quantity
		if stock.Stock != nil {
			if counts[line.Item] > *stock.Stock-stock.Reserved {
				return failure(http.StatusConflict, "out_of_stock", stock.Item.Name+" is out of stock.", field)
			}
			stocked = append(stocked, stockedLine{stock, stock.Stock, line.Quantity})
		}
		response.Items = append(response.Items, PricedLine{line.Item, stock.Item.Name, line.Quantity, stock.Item.Price})
		response.Subtotal += int64(line.Quantity) * stock.Item.Price
	}
	for _, entry := range stocked {
		entry.stock.Reserved += entry.quantity
	}
	d.reservations[key] = reservation{digest: digest, stocked: stocked, response: response, owner: owner}
	d.held++
	return result{status: http.StatusOK, body: response, effect: "reserved stock"}
}

// forget drops a reservation the key memory no longer holds, returning the
// stock it still reserves: one neither released nor committed would
// otherwise keep that stock reserved for good.
func (d *inventory) leaveHeld(key string, entry reservation) {
	d.held--
	for _, old := range d.recent.add(key, reservationSize(len(entry.response.Items)), time.Now()) {
		delete(d.reservations, old)
	}
}

func (d *inventory) release(key string) result {
	if !idempotencyKey(key) {
		return failure(http.StatusBadRequest, "invalid_request", "A valid reservation identity is required.", "")
	}
	entry, found := d.reservations[key]
	if found && entry.state == reservationCommitted {
		return failure(http.StatusConflict, "invalid_transition", "This reservation was already consumed.", "")
	}
	if found && entry.state == reservationReleased {
		return result{status: http.StatusOK, body: map[string]any{"released": true, "held": entry.freed}}
	}
	wasHeld := found && entry.state == reservationHeld
	if wasHeld {
		for _, line := range entry.stocked {
			line.stock.Reserved -= line.quantity
		}
	}
	// A release may arrive before a timed-out prepare. Keep a tombstone so
	// that delayed request cannot reserve orphaned stock afterwards.
	entry.freed = wasHeld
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
	return result{status: http.StatusOK, body: map[string]any{"released": true, "held": wasHeld}}
}

// tombstones keeps each remembered release tombstone, with its arrival time, so a prepare delayed past a reset still finds it.
// A reservation the reset finds held is released by the reset: it becomes a tombstone that freed its hold, so a later
// release answers held and Orders refunds what it owes. It joins the bounded key memory as any tombstone does, so
// repeated holds and resets forget the oldest tombstones once they are older than releaseWindow.
func (d *inventory) tombstones() (map[string]reservation, arrivals) {
	kept := map[string]reservation{}
	recent := measured(d.measure, 0)
	recent.life = releaseWindow
	for _, arrival := range d.recent.keys[d.recent.head:] {
		entry, found := d.reservations[arrival.key]
		if !found || entry.state != reservationReleased {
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
		entry.state, entry.freed, entry.stocked = reservationReleased, true, nil
		kept[key] = entry
		for _, old := range recent.add(key, reservationSize(len(entry.response.Items)), now) {
			delete(kept, old)
		}
	}
	return kept, recent
}

func (d *inventory) reconcile(body []byte) result {
	var request struct {
		Owner string `json:"owner"`
	}
	if !strictObject(body) {
		return failure(http.StatusBadRequest, "invalid_request", "The JSON request is invalid.", "")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil {
		return failure(http.StatusBadRequest, "invalid_request", "The JSON request is invalid.", "")
	}
	if !validOwner(request.Owner) {
		return failure(http.StatusBadRequest, "invalid_request", "A valid reservation owner is required.", "owner")
	}
	released := 0
	for key, entry := range d.reservations {
		if entry.state != reservationHeld || entry.owner == request.Owner {
			continue
		}
		for _, line := range entry.stocked {
			line.stock.Reserved -= line.quantity
		}
		entry.state = reservationReleased
		d.reservations[key] = entry
		d.leaveHeld(key, entry)
		released++
	}
	d.owner = request.Owner
	return result{status: http.StatusOK, body: map[string]any{"released": released}}
}

func (d *inventory) commit(key string) result {
	entry, found := d.reservations[key]
	if !found || entry.state == reservationReleased {
		return notFound()
	}
	if entry.state == reservationHeld {
		for _, line := range entry.stocked {
			*line.available -= line.quantity
			line.stock.Reserved -= line.quantity
		}
		entry.state = reservationCommitted
		d.reservations[key] = entry
		d.leaveHeld(key, entry)
	}
	return result{status: http.StatusOK, body: map[string]any{"committed": true}}
}

// reservationSize estimates the memory of a reservation of lines: its key,
// digest, merchant and flags, and per line a priced line and a count.
func reservationSize(lines int) int { return 512 + 160*lines }
