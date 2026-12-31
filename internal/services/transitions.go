// Order status changes and who may see an order.

package services

import (
	"context"
	"net/http"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

// The order statuses, whose names are part of the API contract.
const (
	orderPlaced    = "placed"
	orderAccepted  = "accepted"
	orderReady     = "ready"
	orderPicked    = "picked_up"
	orderDelivered = "delivered"
	orderCancelled = "cancelled"
)

// A statusRow is one status of an order's life cycle: Inventory holds the
// stock of a live order, whose delivery has not used the stock and whose
// cancellation has not released it.
type statusRow struct {
	name string
	live bool
}

// statusTable is the order life cycle's one definition: every status and
// whether it still holds stock.
func statusTable() [6]statusRow {
	return [6]statusRow{
		{orderPlaced, true},
		{orderAccepted, true},
		{orderReady, true},
		{orderPicked, true},
		{orderDelivered, false},
		{orderCancelled, false},
	}
}

// An orderStep is one action's move between two statuses.
type orderStep struct {
	action string
	from   string
	to     string
}

// orderSteps are the moves an order's status can take.
func orderSteps() [5]orderStep {
	return [5]orderStep{
		{"accept", orderPlaced, orderAccepted},
		{"ready", orderAccepted, orderReady},
		{"pickup", orderReady, orderPicked},
		{"deliver", orderPicked, orderDelivered},
		{"cancel", orderPlaced, orderCancelled},
	}
}

// holdsStock reports an order status whose reservation Inventory still
// holds: neither committed at delivery nor released at cancellation.
func holdsStock(status string) bool {
	for _, row := range statusTable() {
		if row.name == status {
			return row.live
		}
	}
	return false
}

// seesOrder says who reads an order: support and operations, the order's
// own customer and merchant, and a rider only an order that the rider took.
func seesOrder(r *http.Request, order Order) bool {
	subject := r.Header.Get(policy.SubjectHeader)
	return hasRole(r, "SUPPORT") || hasRole(r, "OPERATIONS") ||
		hasRole(r, "CUSTOMER") && order.Customer == subject ||
		ownsMerchant(r, order.Merchant) ||
		hasRole(r, "RIDER") && order.Rider != nil && *order.Rider == subject
}
func (d *orders) transition(r *http.Request, id, action string) result {
	order := d.find(id)
	if order == nil {
		return notFound()
	}
	subject := r.Header.Get(policy.SubjectHeader)
	want, next := "", ""
	for _, step := range orderSteps() {
		if step.action == action {
			want, next = step.from, step.to
		}
	}
	switch action {
	case "accept", "ready":
		if !ownsMerchant(r, order.Merchant) {
			return notFound()
		}
	case "cancel":
		if !hasRole(r, "CUSTOMER") || order.Customer != subject {
			return notFound()
		}
	case "pickup":
		if !hasRole(r, "RIDER") || subject == "" {
			return notFound()
		}
		if order.Rider != nil && *order.Rider != subject {
			return failure(http.StatusConflict, "already_assigned", "Another rider has taken this order.", "")
		}
	case "deliver":
		if !hasRole(r, "RIDER") || order.Rider == nil || *order.Rider != subject {
			return notFound()
		}
	default:
		return notFound()
	}
	if order.Status != want {
		return failure(http.StatusConflict, "invalid_transition", "That action is not available for the current order status.", "")
	}
	key := d.reservations[id]
	if key != "" && action == "deliver" {
		replaced := d.outsideCtx(r.Context(), func(context.Context) { d.retirement.RLock() })
		defer d.retirement.RUnlock()
		if replaced != nil {
			return inventoryUnavailable()
		}
		order = d.find(id)
		if order == nil || order.Status != want {
			return failure(http.StatusConflict, "invalid_transition", "That action is not available for the current order status.", "")
		}
		position := d.index[id]
		var status int
		var err error
		replaced = d.outsideCtx(r.Context(), func(ctx context.Context) {
			status, _, err = d.inventory.call(ctx, "POST", reservationPrefix+key+commitSuffix, nil, key)
			if err != nil || status != http.StatusOK {
				d.faults.report("commit", status, err)
			}
		})
		if replaced != nil {
			return inventoryUnavailable()
		}
		// Checkouts can move the backing array, but retirement holds the index stable.
		order = &d.list[position]
		if err != nil || status >= http.StatusInternalServerError {
			if order.Status == want {
				if payment, ok := owed(*order); ok {
					d.refunds[key] = payment
				}
			}
			return inventoryUnavailable()
		}
		// A 404 says that Inventory lost the reservation in a restart or reset of its own:
		// the goods are with the customer and no stock is left to use, so the delivery counts.
		if status != http.StatusOK && status != http.StatusNotFound {
			return inventoryUnavailable()
		}
		if order.Status != want {
			return failure(http.StatusConflict, "invalid_transition", "That action is not available for the current order status.", "")
		}
		delete(d.refunds, key)
	}
	if action == "pickup" && len(d.board.carried[subject]) >= maxCarried {
		return failure(http.StatusConflict, "delivery_limit", "Deliver one of your orders before taking another job.", "")
	}
	position := d.index[id]
	d.board.drop(position, order)
	if action == "pickup" {
		rider := subject
		order.Rider = &rider
	}
	if action == "cancel" {
		if payment, ok := owed(*order); ok {
			d.credit(payment)
		}
	}
	if action == "cancel" {
		if martOrder(*order) {
			d.martOrders[order.Customer]--
		}
		// Reports leave cancelled orders out, so pages read before and after do not add up.
		d.pageEpoch++
	}
	order.Status = next
	d.board.add(position, order)
	order.Timeline = append(order.Timeline, TimelineEntry{next, time.Now().UTC()})
	res := result{status: http.StatusOK, body: map[string]any{"order": *order}, effect: next + " " + id}
	// The order is cancelled, and its wallet payment returned, before the
	// release and whether or not Inventory confirms it: an unconfirmed
	// release stays pending and is retried. Nothing reads order after it.
	if key != "" && action == "cancel" {
		d.release(r.Context(), key, time.Now().Add(cleanupTimeout))
	}
	return res
}
