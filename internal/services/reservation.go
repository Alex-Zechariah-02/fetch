// Stock reservations for checkout: reserve, commit and reconcile.

package services

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	ownerReplaced = "owner_replaced"
	releaseWindow = time.Minute
	maxHeld       = 20000
	// reservationBody caps a reservation call's body: a checkout's lines.
	reservationBody = orderBody
)

// ownerClaim names the owning Orders process in a reconcile request.
type ownerClaim struct {
	Owner string `json:"owner"`
}

type reservation struct {
	digest   [32]byte
	stocked  []stockedLine
	response reservationResult
	state    reservationState
	owner    string
	// tomb: how this reservation's release record came to be; zero while it holds stock or after a commit.
	tomb tomb
}

// idBytes sizes the owner ID; hex-encoded it is twice as long.
const idBytes = 16

func validOwner(owner string) bool {
	if len(owner) != 2*idBytes {
		return false
	}
	for _, c := range owner {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func randomID() string {
	var value [idBytes]byte
	rand.Read(value[:])
	return hex.EncodeToString(value[:])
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
		return failure(http.StatusConflict, ownerReplaced, "Another Orders process owns the reservations.", "")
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
	if rejected := decodeBody(r, body, reservationBody, &request); rejected != nil {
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

// leaveHeld moves a reservation that stopped holding stock out of the held
// count and into the bounded key memory, deleting the reservations that
// memory forgets.
func (d *inventory) leaveHeld(key string, entry reservation) {
	d.held--
	for _, old := range d.recent.add(key, reservationSize(len(entry.response.Items)), time.Now()) {
		delete(d.reservations, old)
	}
}

func (d *inventory) reconcile(body []byte) result {
	var request ownerClaim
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
		entry.tomb = tombClaimed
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
