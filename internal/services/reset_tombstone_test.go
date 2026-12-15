// Reset tombstones: the holds a reset releases join Inventory's bounded key
// memory, are forgotten by count once older than releaseWindow, and refuse a
// prepare delayed past the reset.

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Alex-Zechariah-02/fetch/internal/timetest"
)

// A reset releases every held reservation into a tombstone. Cycles of holds
// and resets keep the key memory within twice its count once the earlier
// tombstones are older than releaseWindow; a younger tombstone stays even
// over that count, and every reset's tombstone refuses a prepare delayed past
// it without reserving stock.
func TestResetTombstonesStayBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stock := &inventory{measure: true}
		stock.reset()
		body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
		prepare := func(key string) result {
			request := httptest.NewRequest(http.MethodPost, "/internal/reservations", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Idempotency-Key", key)
			request.Header.Set(ownerHeader, firstOwner)
			return stock.reserve(request, []byte(body))
		}
		// cycle holds measureKeys reservations and one real one under probe, then resets.
		cycle := func(n int, probe string) {
			for i := range measureKeys {
				stock.reservations[fmt.Sprintf("reset-hold-%d-%06d", n, i)] = reservation{state: reservationHeld}
			}
			if answer := prepare(probe); answer.status != http.StatusOK {
				t.Fatalf("cycle %d: prepare %d", n, answer.status)
			}
			stock.reset()
		}
		// refused checks that a prepare delayed past a reset meets its tombstone, not a hold.
		refused := func(probe string) {
			answer := prepare(probe)
			encoded, err := json.Marshal(answer.body)
			if err != nil || answer.status != http.StatusConflict || !strings.Contains(string(encoded), "idempotency_conflict") {
				t.Fatalf("delayed prepare %s: %d %s", probe, answer.status, encoded)
			}
			for _, line := range stock.items {
				if line.Reserved != 0 {
					t.Fatalf("delayed prepare %s reserved %d of %s", probe, line.Reserved, line.Item.ID)
				}
			}
		}
		for n := range 4 {
			probe := fmt.Sprintf("reset-probe-%d-000000", n)
			cycle(n, probe)
			refused(probe)
			if err := timetest.Elapse(t.Context(), 2*releaseWindow); err != nil {
				t.Fatal(err)
			}
		}
		if held := stock.recent.held(); held >= 2*measureKeys || len(stock.reservations) >= 2*measureKeys {
			t.Fatalf("after four cycles: %d keys remembered, %d reservations, bound %d", held, len(stock.reservations), 2*measureKeys)
		}
		// Two resets inside one releaseWindow: the first one's tombstones are young, so none is forgotten.
		cycle(4, "reset-probe-4-000000")
		cycle(5, "reset-probe-5-000000")
		refused("reset-probe-4-000000")
		refused("reset-probe-5-000000")
	})
}
