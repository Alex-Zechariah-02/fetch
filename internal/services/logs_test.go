// The service log keeps what answers and receipts cannot: a reset that
// clears the receipts, and why Accounts could not sign a token.

package services

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestServiceLogsResetAndSigningFailure(t *testing.T) {
	t.Parallel()
	var record bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&record, nil))
	s := newService(t, Config{Name: "support", Keys: testKeys("support"), OrdersURL: unusedOrders, Log: log})
	serviceRequest(s, fixture{method: "GET", path: "/support/mine", subject: "cust-002", roles: "CUSTOMER"})
	reset := httptest.NewRequest("POST", "/reset", nil)
	reset.Header.Set("Authorization", "Bearer "+string(testSecret))
	w := httptest.NewRecorder()
	s.Control(testSecret).ServeHTTP(w, reset)
	var entry struct {
		Answers int `json:"answers"`
	}
	if err := json.Unmarshal(record.Bytes(), &entry); err != nil {
		t.Fatalf("reset record not parsed: %v", err)
	}
	if w.Code != http.StatusOK || !strings.Contains(record.String(), "reset to the seed") || entry.Answers != 1 {
		t.Fatalf("reset %d, recorded %q", w.Code, record.String())
	}

	_, _, settings := accountService(t)
	accounts := newService(t, Config{Name: "accounts", Keys: testKeys("accounts"), SigningSettingsFile: settings, Log: log})
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	login := serviceRequest(accounts, fixture{method: "POST", path: "/accounts/login", body: `{"email":"customer1@fetch.test","password":"FetchDemo2026!"}`})
	if login.Code != http.StatusServiceUnavailable || strings.Contains(login.Body.String(), settings) {
		t.Fatalf("sign-in without signing settings: %d %s", login.Code, login.Body)
	}
	if !strings.Contains(record.String(), "token not signed") || !strings.Contains(record.String(), "accounts.json") {
		t.Fatalf("the signing failure was not recorded with its cause: %q", record.String())
	}
}
