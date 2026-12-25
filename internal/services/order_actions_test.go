// Every order action in every order status through the API: the status it
// leads to, or its refusal and an unchanged order.

package services

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestOrderActionsInEveryStatus(t *testing.T) {
	t.Parallel()
	callers := map[string]struct{ subject, roles string }{
		"accept":  {"merchant-005", "MERCHANT"},
		"ready":   {"merchant-005", "MERCHANT"},
		"pickup":  {"rider-01", "RIDER"},
		"deliver": {"rider-01", "RIDER"},
		"cancel":  {"cust-003", "CUSTOMER"},
	}
	// Delivery is hidden from a rider who has not taken the order, so it
	// answers not_found, not invalid_transition, until the pickup.
	table := map[string]struct {
		path []string
		want map[string]string
	}{
		"placed": {nil, map[string]string{
			"accept": "accepted", "ready": "invalid_transition", "pickup": "invalid_transition", "deliver": "not_found", "cancel": "cancelled"}},
		"accepted": {[]string{"accept"}, map[string]string{
			"accept": "invalid_transition", "ready": "ready", "pickup": "invalid_transition", "deliver": "not_found", "cancel": "invalid_transition"}},
		"ready": {[]string{"accept", "ready"}, map[string]string{
			"accept": "invalid_transition", "ready": "invalid_transition", "pickup": "picked_up", "deliver": "not_found", "cancel": "invalid_transition"}},
		"picked_up": {[]string{"accept", "ready", "pickup"}, map[string]string{
			"accept": "invalid_transition", "ready": "invalid_transition", "pickup": "invalid_transition", "deliver": "delivered", "cancel": "invalid_transition"}},
		"delivered": {[]string{"accept", "ready", "pickup", "deliver"}, map[string]string{
			"accept": "invalid_transition", "ready": "invalid_transition", "pickup": "invalid_transition", "deliver": "invalid_transition", "cancel": "invalid_transition"}},
		"cancelled": {[]string{"cancel"}, map[string]string{
			"accept": "invalid_transition", "ready": "invalid_transition", "pickup": "invalid_transition", "deliver": "not_found", "cancel": "invalid_transition"}},
	}
	refusals := map[string]int{"invalid_transition": http.StatusConflict, "not_found": http.StatusNotFound}
	for _, row := range statusTable() {
		if _, listed := table[row.name]; !listed {
			t.Errorf("status %q has no row here", row.name)
		}
	}
	for status, row := range table {
		for action, want := range row.want {
			t.Run(status+"/"+action, func(t *testing.T) {
				t.Parallel()
				_, orders := newCommerce(t)
				if w := testCheckout(orders, checkoutBody); w.Code != http.StatusCreated {
					t.Fatalf("checkout: %d %s", w.Code, w.Body)
				}
				for _, step := range row.path {
					if w := orderAction(orders, step, callers[step].subject, callers[step].roles); w.Code != http.StatusOK {
						t.Fatalf("%s on the way to %s: %d %s", step, status, w.Code, w.Body)
					}
				}
				before, reached := orderDetail(t, orders)
				if reached.Status != status {
					t.Fatalf("the order is %s, want %s", reached.Status, status)
				}
				w := orderAction(orders, action, callers[action].subject, callers[action].roles)
				after, order := orderDetail(t, orders)
				code, refused := refusals[want]
				if !refused {
					if w.Code != http.StatusOK || order.Status != want {
						t.Fatalf("answered %d %s, order now %s; want %s", w.Code, w.Body, order.Status, want)
					}
					return
				}
				if w.Code != code || !strings.Contains(w.Body.String(), `"error":"`+want+`"`) {
					t.Errorf("answered %d %s, want %d %s", w.Code, w.Body, code, want)
				}
				if after != before {
					t.Errorf("the refused action changed the order from %s to %s", before, after)
				}
			})
		}
	}
}

// orderDetail is the checked-out order as support reads it: the answer's
// text and its order.
func orderDetail(t *testing.T, orders *Service) (string, Order) {
	t.Helper()
	w := serviceRequest(orders, fixture{method: http.MethodGet, path: "/orders/detail/ORD-1005", subject: "support-01", roles: "SUPPORT"})
	var answer struct {
		Order Order `json:"order"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusOK {
		t.Fatalf("order detail: %d %s", w.Code, w.Body)
	}
	return w.Body.String(), answer.Order
}
