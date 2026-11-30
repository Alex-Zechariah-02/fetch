// Order status changes and who may see an order.

package services

import (
	"net/http"
	"time"
)

func seesOrder(r *http.Request, order Order) bool {
	subject := r.Header.Get("X-Gateway-Subject")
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
	subject := r.Header.Get("X-Gateway-Subject")
	want, next := "", ""
	switch action {
	case "accept", "ready":
		if !ownsMerchant(r, order.Merchant) {
			return notFound()
		}
		if action == "accept" {
			want, next = "placed", "accepted"
		} else {
			want, next = "accepted", "ready"
		}
	case "cancel":
		if !hasRole(r, "CUSTOMER") || order.Customer != subject {
			return notFound()
		}
		want, next = "placed", "cancelled"
	case "pickup":
		if !hasRole(r, "RIDER") || subject == "" {
			return notFound()
		}
		if order.Rider != nil && *order.Rider != subject {
			return failure(http.StatusConflict, "already_assigned", "Another rider has taken this order.", "")
		}
		want, next = "ready", "picked_up"
	case "deliver":
		if !hasRole(r, "RIDER") || order.Rider == nil || *order.Rider != subject {
			return notFound()
		}
		want, next = "picked_up", "delivered"
	default:
		return notFound()
	}
	if order.Status != want {
		return failure(http.StatusConflict, "invalid_transition", "That action is not available for the current order status.", "")
	}
	key := d.reservations[id]
	if key != "" && action == "deliver" {
		var status int
		var err error
		epoch := d.epoch
		d.outside(r.Context(), func() {
			status, _, err = d.inventory.call(r.Context(), "POST", "/internal/reservations/"+key+"/commit", nil, key)
		})
		if err != nil || status != http.StatusOK || d.epoch != epoch {
			return inventoryUnavailable()
		}
		// The list may have moved and the order changed while Inventory
		// answered: it is found and checked again. A second commit of one
		// reservation changes nothing at Inventory.
		order = d.find(id)
		if order == nil || order.Status != want {
			return failure(http.StatusConflict, "invalid_transition", "That action is not available for the current order status.", "")
		}
	}
	if action == "pickup" && len(d.carried(subject)) >= maxCarried {
		return failure(http.StatusConflict, "delivery_limit", "Deliver one of your orders before taking another job.", "")
	}
	if action == "pickup" {
		rider := subject
		order.Rider = &rider
	}
	if action == "cancel" && order.Payment == "wallet" {
		d.wallets[subject] += order.Total
	}
	if action == "cancel" && martOrder(*order) {
		d.martOrders[order.Customer]--
	}
	order.Status = next
	order.Timeline = append(order.Timeline, TimelineEntry{next, time.Now().UTC()})
	res := result{status: http.StatusOK, body: map[string]any{"order": *order}, effect: next + " " + id}
	// The order is cancelled, and its wallet payment returned, before the
	// release and whether or not Inventory confirms it: an unconfirmed
	// release stays pending and is retried. Nothing reads order after it.
	if key != "" && action == "cancel" {
		d.release(r.Context(), key)
	}
	return res
}
