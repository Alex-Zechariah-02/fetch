// The receipts of API requests and of internal calls are kept apart and listed
// together: each kind keeps its newest 10,000, in the order they arrived.

package services

import (
	"net/http"
	"slices"
	"testing"
)

func TestReceiptsOfBothKindsKeepTheirOrder(t *testing.T) {
	t.Parallel()
	s := newService(t, Config{Name: "inventory", Keys: newSecrets().keys("inventory")})
	const kept = 10_000
	type arrival struct {
		seq      int
		internal bool
	}
	var api, internal []arrival
	// Two internal calls follow every second API request, so the kinds
	// alternate unevenly and let go at different times.
	for i := range kept + 7 {
		serviceRequest(s, fixture{method: http.MethodGet, path: "/inventory/categories"})
		api = append(api, arrival{len(api) + len(internal) + 1, false})
		for range 1 + i%2 {
			reserveRequest(s, http.MethodGet, "/internal/merchants/MER-001", "", "")
			internal = append(internal, arrival{len(api) + len(internal) + 1, true})
		}
	}
	gone := len(api) + len(internal) - 2*kept
	want := append(slices.Clone(api[len(api)-kept:]), internal[len(internal)-kept:]...)
	slices.SortFunc(want, func(a, b arrival) int { return a.seq - b.seq })
	receipts, dropped := controlReceipts(t, s)
	got := make([]arrival, len(receipts))
	for i, receipt := range receipts {
		got[i] = arrival{receipt.Seq, receipt.Internal}
	}
	if dropped != gone || len(got) != len(want) {
		t.Fatalf("%d receipts and %d let go, want %d and %d", len(got), dropped, len(want), gone)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("receipt %d is %+v, want %+v", i, got[i], want[i])
		}
	}
	if w := controlAnswer(s, http.MethodPost, ResetPath); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	if left, dropped := controlReceipts(t, s); len(left) != 0 || dropped != 0 {
		t.Fatalf("after a reset: %d receipts, %d let go", len(left), dropped)
	}
}
