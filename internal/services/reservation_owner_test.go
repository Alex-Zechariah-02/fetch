// Reservation ownership and retention: held reservations survive count
// eviction, completed identities live at least releaseWindow, the held cap
// refuses new stock holds, and reconciliation replaces one owner with another.

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	firstOwner  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	secondOwner = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func ownerRequest(s *Service, method, path, body, key, owner string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("X-Service-Key", string(s.callers["orders"]))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	if owner != "" {
		r.Header.Set("X-Reservation-Owner", owner)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func inventoryData(t *testing.T, s *Service) *inventory {
	t.Helper()
	d, ok := s.data.(*inventory)
	if !ok {
		t.Fatalf("inventory data is %T", s.data)
	}
	return d
}

func releasedCount(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("reconcile: %d %s", w.Code, w.Body)
	}
	var answer struct {
		Released int `json:"released"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatalf("reconcile answer: %v", err)
	}
	return answer.Released
}

func TestHeldReservationSurvivesCountEviction(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	d := inventoryData(t, s)
	d.recent.limit = 1
	d.recent.life = 0
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	firstKey := "held-survives-count-01"
	if w := ownerRequest(s, "POST", "/internal/reservations", body, firstKey, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("first reservation: %d %s", w.Code, w.Body)
	}
	for i := range 4 {
		key := fmt.Sprintf("held-eviction-extra-%02d", i)
		if w := ownerRequest(s, "POST", "/internal/reservations", body, key, firstOwner); w.Code != http.StatusOK {
			t.Fatalf("extra reservation %d: %d %s", i, w.Code, w.Body)
		}
	}
	if w := ownerRequest(s, "POST", "/internal/reservations/"+firstKey+"/commit", "", firstKey, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("commit after count eviction: %d %s", w.Code, w.Body)
	}
}

func TestReleasedIdentityWaitsOutReleaseWindow(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	d := inventoryData(t, s)
	d.recent.limit = 1
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	key := "released-window-000001"
	if w := ownerRequest(s, "POST", "/internal/reservations", body, key, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("reservation: %d %s", w.Code, w.Body)
	}
	if w := ownerRequest(s, "DELETE", "/internal/reservations/"+key, "", key, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("release: %d %s", w.Code, w.Body)
	}
	extra := "released-window-extra-01"
	if w := ownerRequest(s, "DELETE", "/internal/reservations/"+extra, "", extra, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("first eviction record: %d %s", w.Code, w.Body)
	}
	if w := ownerRequest(s, "POST", "/internal/reservations", body, key, firstOwner); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"error":"idempotency_conflict"`) {
		t.Fatalf("released identity inside releaseWindow: %d %s", w.Code, w.Body)
	}
	d.recent.life = 0
	extra = "released-window-extra-02"
	if w := ownerRequest(s, "DELETE", "/internal/reservations/"+extra, "", extra, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("second eviction record: %d %s", w.Code, w.Body)
	}
	if w := ownerRequest(s, "POST", "/internal/reservations", body, key, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("released identity after eviction: %d %s", w.Code, w.Body)
	}
}

func TestHeldReservationCapRefusesNew(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	d := inventoryData(t, s)
	d.limit = 1
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	if w := ownerRequest(s, "POST", "/internal/reservations", body, "held-cap-first-0001", firstOwner); w.Code != http.StatusOK {
		t.Fatalf("first reservation: %d %s", w.Code, w.Body)
	}
	w := ownerRequest(s, "POST", "/internal/reservations", body, "held-cap-second-001", firstOwner)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"error":"inventory_busy"`) {
		t.Fatalf("second reservation at the cap: %d %s", w.Code, w.Body)
	}
	if d.item("ITM-501").Reserved != 1 {
		t.Fatalf("the refused reservation changed stock: %d reserved", d.item("ITM-501").Reserved)
	}
	if w := ownerRequest(s, "DELETE", "/internal/reservations/held-cap-first-0001", "", "", firstOwner); w.Code != http.StatusOK {
		t.Fatalf("release at the cap: %d %s", w.Code, w.Body)
	}
	if w := ownerRequest(s, "POST", "/internal/reservations", body, "held-cap-second-001", firstOwner); w.Code != http.StatusOK {
		t.Fatalf("reservation after a release below the cap: %d %s", w.Code, w.Body)
	}
}

func TestReconcileReleasesOtherOwners(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	d := inventoryData(t, s)
	firstBody := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":2}]}`
	secondBody := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":3}]}`
	firstKey := "reconcile-owner-a-0001"
	secondKey := "reconcile-owner-b-0001"
	if w := ownerRequest(s, "POST", "/internal/reservations", firstBody, firstKey, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("first owner's reservation: %d %s", w.Code, w.Body)
	}
	if w := ownerRequest(s, "POST", "/internal/reservations", secondBody, secondKey, secondOwner); w.Code != http.StatusOK {
		t.Fatalf("second owner's reservation: %d %s", w.Code, w.Body)
	}
	reconcile := `{"owner":"` + secondOwner + `"}`
	if got := releasedCount(t, ownerRequest(s, "POST", "/internal/reservations/reconcile", reconcile, "", "")); got != 1 {
		t.Fatalf("reconcile released %d reservations, want 1", got)
	}
	if d.item("ITM-501").Reserved != 3 {
		t.Fatalf("reconcile left %d reserved, want the second owner's 3", d.item("ITM-501").Reserved)
	}
	if got := releasedCount(t, ownerRequest(s, "POST", "/internal/reservations/reconcile", reconcile, "", "")); got != 0 {
		t.Fatalf("repeated reconcile released %d reservations, want 0", got)
	}
	for _, body := range []string{`{}`, `{"owner":"bad"}`, `{"owner":"` + secondOwner + `","extra":1}`} {
		if w := ownerRequest(s, "POST", "/internal/reservations/reconcile", body, "", ""); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error":"invalid_request"`) {
			t.Fatalf("reconcile body %s: %d %s", body, w.Code, w.Body)
		}
	}
	if w := ownerRequest(s, "POST", "/internal/reservations/"+secondKey+"/commit", "", secondKey, secondOwner); w.Code != http.StatusOK {
		t.Fatalf("commit of the current owner's reservation: %d %s", w.Code, w.Body)
	}
	if d.item("ITM-501").Reserved != 0 {
		t.Fatalf("commit left %d reserved", d.item("ITM-501").Reserved)
	}
}

func TestReplacedOwnerCannotReserve(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	key := "replaced-owner-key-001"
	if w := ownerRequest(s, "POST", "/internal/reservations", body, key, firstOwner); w.Code != http.StatusOK {
		t.Fatalf("first owner's reservation: %d %s", w.Code, w.Body)
	}
	reconcile := `{"owner":"` + secondOwner + `"}`
	if got := releasedCount(t, ownerRequest(s, "POST", "/internal/reservations/reconcile", reconcile, "", "")); got != 1 {
		t.Fatalf("reconcile released %d reservations, want 1", got)
	}
	w := ownerRequest(s, "POST", "/internal/reservations", body, key, firstOwner)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"error":"owner_replaced"`) {
		t.Fatalf("replaced owner's reservation: %d %s", w.Code, w.Body)
	}
}

func TestReservationOwnerHeaderRequired(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	for _, tc := range []struct {
		name  string
		owner string
	}{
		{"missing", ""},
		{"short", "aaaa"},
		{"uppercase", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	} {
		key := "owner-header-" + tc.name + "-0001"
		w := ownerRequest(s, "POST", "/internal/reservations", body, key, tc.owner)
		var problem apiError
		if json.Unmarshal(w.Body.Bytes(), &problem) != nil || w.Code != http.StatusBadRequest || problem.Error != "invalid_request" || problem.Field != "X-Reservation-Owner" {
			t.Errorf("%s owner header: %d %s", tc.name, w.Code, w.Body)
		}
	}
}

func TestRepeatedReleaseAnswersHeld(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	if w := ownerRequest(s, "POST", "/internal/reservations", body, "release-repeat-01", firstOwner); w.Code != http.StatusOK {
		t.Fatalf("reservation: %d %s", w.Code, w.Body)
	}
	for i := range 2 {
		w := ownerRequest(s, "DELETE", "/internal/reservations/release-repeat-01", "", "", "")
		var answer struct {
			Held bool `json:"held"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil || !answer.Held {
			t.Fatalf("release %d: %d %s", i, w.Code, w.Body)
		}
	}
}

func TestResetReleasesHeldReservation(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	if w := ownerRequest(s, "POST", "/internal/reservations", body, "reset-held-reservation-01", firstOwner); w.Code != http.StatusOK {
		t.Fatalf("reservation: %d %s", w.Code, w.Body)
	}
	if w := controlAnswer(s, http.MethodPost, "/reset"); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	w := ownerRequest(s, "DELETE", "/internal/reservations/reset-held-reservation-01", "", "", "")
	var answer struct {
		Held bool `json:"held"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil || !answer.Held {
		t.Fatalf("release after reset: %d %s", w.Code, w.Body)
	}
}

func TestResetKeepsReleaseTombstone(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	s := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	if w := ownerRequest(s, "DELETE", "/internal/reservations/reset-tombstone-01", "", "", ""); w.Code != http.StatusOK {
		t.Fatalf("release: %d %s", w.Code, w.Body)
	}
	if w := controlAnswer(s, http.MethodPost, "/reset"); w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body)
	}
	body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
	if w := ownerRequest(s, "POST", "/internal/reservations", body, "reset-tombstone-01", firstOwner); w.Code != http.StatusConflict {
		t.Fatalf("reservation on a kept tombstone: %d %s", w.Code, w.Body)
	}
	if d := inventoryData(t, s); d.item("ITM-501").Reserved != 0 {
		t.Fatalf("delayed prepare reserved %d", d.item("ITM-501").Reserved)
	}
}
