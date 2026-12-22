// Order status changes and who may see an order.

package services

import (
	"context"
	"net/http"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

func seesOrder(r *http.Request, order Order) bool {
	subject := r.Header.Get(policy.SubjectHeader)
	return hasRole(r, "SUPPORT") || hasRole(r, "OPERATIONS") ||
		hasRole(r, "CUSTOMER") && order.Customer == subject ||
		ownsMerchant(r, order.Merchant) ||
		hasRole(r, "RIDER") && (order.Rider != nil && *order.Rider == subject ||
			order.Status == "ready" && order.Rider == nil)
}
func (d *orders) transition(r *http.Request, id, action string) result {
	order := d.find(id)
	if order == nil {
		return notFound()
	}
	subject := r.Header.Get(policy.SubjectHeader)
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
		epoch := d.epoch
		d.outside(r.Context(), d.retirement.RLock)
		defer d.retirement.RUnlock()
		if d.epoch != epoch {
			return inventoryUnavailable()
		}
		order = d.find(id)
		if order == nil || order.Status != want {
			return failure(http.StatusConflict, "invalid_transition", "That action is not available for the current order status.", "")
		}
		position := d.index[id]
		var status int
		var err error
		d.outsideCtx(r.Context(), func(ctx context.Context) {
			status, _, err = d.inventory.call(ctx, "POST", "/internal/reservations/"+key+"/commit", nil, key)
		})
		// Checkouts can move the backing array, but retirement holds the index stable.
		order = &d.list[position]
		if err != nil || status >= http.StatusInternalServerError {
			if order.Status == want && order.Payment == paymentWallet {
				d.refunds[key] = refund{order.Customer, order.Total}
			}
			return inventoryUnavailable()
		}
		if status != http.StatusOK {
			return inventoryUnavailable()
		}
		if order.Status != want {
			return failure(http.StatusConflict, "invalid_transition", "That action is not available for the current order status.", "")
		}
		delete(d.refunds, key)
	}
	if action == "pickup" && len(d.carried(subject)) >= maxCarried {
		return failure(http.StatusConflict, "delivery_limit", "Deliver one of your orders before taking another job.", "")
	}
	if action == "pickup" {
		rider := subject
		order.Rider = &rider
	}
	if action == "cancel" && order.Payment == paymentWallet {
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
		d.release(r.Context(), key, time.Now().Add(cleanupTimeout))
	}
	return res
}
