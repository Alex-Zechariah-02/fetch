// What a rider's board and a refused pickup cost among many orders.

package services

import (
	"net/http"
	"testing"
)

// BenchmarkJobs works among 10,000 orders: 40 wait for a rider, spread over the
// list, and rider-001 carries as many as a rider may.
func BenchmarkJobs(b *testing.B) {
	const count, step = 10_000, 250
	rider, waiting := "rider-001", ""
	s := filled(b, count, func(n int, order *Order) {
		switch {
		case n%step == 0:
			order.Status, waiting = orderReady, order.ID
		case n%step == 1 && n < maxCarried*step:
			order.Status, order.Rider = orderPicked, &rider
		}
	})
	for _, tc := range []struct {
		name, method, path string
		want               int
	}{
		{"board", http.MethodGet, "/orders/jobs", http.StatusOK},
		{"pickup", http.MethodPost, "/orders/pickup/" + waiting, http.StatusConflict},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if w := serviceRequest(s, fixture{method: tc.method, path: tc.path, subject: rider, roles: "RIDER"}); w.Code != tc.want {
					b.Fatalf("%d %s", w.Code, w.Body)
				}
			}
		})
	}
}
