// Measurement mode: receipts become uncapped counts and the load accounts
// exist, while the default mode keeps its newest receipts and its seed.

package services

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/timetest"
)

func TestMeasureCountsReceiptsWithoutCap(t *testing.T) {
	secrets := newSecrets()
	orders, err := New(t.Context(), Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: "http://127.0.0.1:9", Measure: true})
	if err != nil {
		t.Fatal(err)
	}
	for range maxReceipts + 1 {
		if w := serviceRequest(orders, fixture{method: "GET", path: "/orders/wallet", subject: "load-1000", roles: "CUSTOMER"}); w.Code != http.StatusOK {
			t.Fatalf("wallet of a load account: status %d %s", w.Code, w.Body)
		}
	}
	serviceRequest(orders, fixture{method: "GET", path: "/nowhere"})
	w := httptest.NewRecorder()
	orders.Control(secrets.control).ServeHTTP(w, controlRequestWith(secrets.control, "GET", "/receipts"))
	var got counts
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Mode != "count" || got.Total != maxReceipts+2 || got.ByStatus[http.StatusOK] != maxReceipts+1 || got.ByStatus[http.StatusNotFound] != 1 {
		t.Fatalf("receipt counts: %s", w.Body)
	}
	reset := httptest.NewRecorder()
	orders.Control(secrets.control).ServeHTTP(reset, controlRequestWith(secrets.control, "POST", "/reset"))
	if reset.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", reset.Code, reset.Body)
	}
	w = httptest.NewRecorder()
	orders.Control(secrets.control).ServeHTTP(w, controlRequestWith(secrets.control, "GET", "/receipts"))
	got = counts{}
	if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Total != 0 || len(got.ByStatus) != 0 {
		t.Fatalf("counts after reset: %s", w.Body)
	}
}

// A service that has answered more than maxReceipts requests still answers:
// it holds the newest ones in order, numbered from the reset, and reports how
// many older ones it let go.
func TestReceiptsKeepNewest(t *testing.T) {
	secrets := newSecrets()
	support, err := New(t.Context(), Config{Name: "support", Keys: secrets.keys("support"), OrdersURL: unusedOrders})
	if err != nil {
		t.Fatal(err)
	}
	const extra = 3
	for range maxReceipts + extra {
		if w := serviceRequest(support, fixture{method: "GET", path: "/nowhere"}); w.Code != http.StatusNotFound {
			t.Fatalf("a request past the receipt limit: status %d %s", w.Code, w.Body)
		}
	}
	var got struct {
		Receipts []Receipt `json:"receipts"`
		Dropped  int       `json:"dropped"`
	}
	w := httptest.NewRecorder()
	support.Control(secrets.control).ServeHTTP(w, controlRequestWith(secrets.control, "GET", "/receipts"))
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Receipts) != maxReceipts || got.Dropped != extra {
		t.Fatalf("receipts held %d, dropped %d (%v)", len(got.Receipts), got.Dropped, err)
	}
	for i, receipt := range got.Receipts {
		if receipt.Seq != extra+1+i {
			t.Fatalf("receipt %d has seq %d, want %d", i, receipt.Seq, extra+1+i)
		}
	}
	reset := httptest.NewRecorder()
	support.Control(secrets.control).ServeHTTP(reset, controlRequestWith(secrets.control, "POST", "/reset"))
	if reset.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", reset.Code, reset.Body)
	}
	serviceRequest(support, fixture{method: "GET", path: "/nowhere"})
	if len(support.recent.receipts) != 1 || support.recent.receipts[0].Seq != 1 || support.recent.dropped != 0 {
		t.Fatalf("after reset: %d receipts, first seq %d, dropped %d", len(support.recent.receipts), support.recent.receipts[0].Seq, support.recent.dropped)
	}
}

func TestLoadAccountsOnlyInMeasureMode(t *testing.T) {
	plain, _, settings := accountService(t)
	measured, err := New(t.Context(), Config{Name: "accounts", Keys: testKeys("accounts"), SigningSettingsFile: settings, Measure: true})
	if err != nil {
		t.Fatal(err)
	}
	login := `{"email":"load0001@fetch.test","password":"` + demoPassword + `"}`
	if w := serviceRequest(measured, fixture{method: "POST", path: "/accounts/login", body: login}); w.Code != http.StatusOK {
		t.Fatalf("load account in measurement mode: status %d %s", w.Code, w.Body)
	}
	if w := serviceRequest(plain, fixture{method: "POST", path: "/accounts/login", body: login}); w.Code != http.StatusUnauthorized {
		t.Fatalf("load account outside measurement mode: status %d", w.Code)
	}
}

func controlRequestWith(secret []byte, method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Bearer "+string(secret))
	return r
}

// A measurement run keeps the seed orders and the newest placed ones and
// forgets the oldest identities; outside measurement mode nothing is dropped.
func TestMeasureBoundsData(t *testing.T) {
	s := newSecrets()
	server := httptest.NewServer(newService(t, Config{Name: "inventory", Keys: s.keys("inventory")}))
	t.Cleanup(server.Close)
	checkout := `{"merchant":"MER-001","items":[{"item":"ITM-001","quantity":1}],"address":{"line1":"12 Jalan Telawi 3","postcode":"59100","city":"Kuala Lumpur","state":"Wilayah Persekutuan Kuala Lumpur"},"payment":"cash"}`
	place := func(s *Service, n int) {
		for range n {
			if w := serviceRequest(s, fixture{method: "POST", path: "/orders", body: checkout, subject: "cust-001", roles: "CUSTOMER"}); w.Code != http.StatusCreated {
				t.Fatalf("checkout: %d %s", w.Code, w.Body)
			}
		}
	}
	// listed is every order ID the list endpoint holds, newest first.
	listed := func(s *Service) []string {
		ids := []string{}
		after := ""
		for {
			w := serviceRequest(s, fixture{method: "GET", path: fmt.Sprintf("/orders?limit=%d&after=%s", maxPage, after), subject: "ops-01", roles: "OPERATIONS"})
			var page struct {
				Items []Order `json:"items"`
				Next  string  `json:"next"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
				t.Fatalf("order list after %q: %d %s", after, w.Code, w.Body)
			}
			for _, order := range page.Items {
				ids = append(ids, order.ID)
			}
			if page.Next == "" {
				return ids
			}
			after = page.Next
		}
	}
	run := newService(t, Config{Name: "orders", Keys: s.keys("orders"), InventoryURL: server.URL, Measure: true})
	seed := len(seedOrders())
	next := nextNumber(seedOrders())
	place(run, 2*measureOrders)
	ids := listed(run)
	data, ok := run.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", run.data)
	}
	first, last := ids[len(ids)-seed-1], ids[0]
	if len(ids) != seed+measureOrders || len(data.reservations) != measureOrders ||
		first != fmt.Sprintf("ORD-%04d", next+measureOrders) || last != fmt.Sprintf("ORD-%04d", next+2*measureOrders-1) ||
		ids[len(ids)-1] != seedOrders()[0].ID {
		t.Fatalf("measured run holds %d orders (%s to %s), %d reservations", len(ids), first, last, len(data.reservations))
	}
	// Outside measurement mode the bound is larger and stays below the
	// reports' bound.
	// Inventory serves one Orders owner at a time, so this run has its own.
	s = newSecrets()
	own := httptest.NewServer(newService(t, Config{Name: "inventory", Keys: s.keys("inventory")}))
	t.Cleanup(own.Close)
	plain := newService(t, Config{Name: "orders", Keys: s.keys("orders"), InventoryURL: own.URL})
	place(plain, 2*measureOrders)
	ids = listed(plain)
	if len(ids) != seed+2*measureOrders {
		t.Fatalf("default mode dropped orders early: %d", len(ids))
	}
	place(plain, 2*keptOrders-2*measureOrders)
	ids = listed(plain)
	if len(ids) != seed+keptOrders || seed+2*keptOrders > maxReportOrders {
		t.Fatalf("default mode holds %d orders", len(ids))
	}

	keys := arrivals{limit: 2, maxBytes: keptBytes}
	var forgotten []string
	start := time.Now()
	for _, key := range []string{"a", "b", "c", "d", "e"} {
		forgotten = append(forgotten, keys.add(key, 1, start)...)
	}
	if strings.Join(forgotten, "") != "ab" || keys.held() != 3 || keys.keys[keys.head].key != "c" {
		t.Fatalf("forgotten %v, kept %v", forgotten, keys.keys)
	}
	if kept := measured(false, 0); kept.limit != keptKeys {
		t.Fatalf("a service outside measurement mode keeps %d keys", kept.limit)
	}
	// Outside measurement mode checkout identities are kept a day, in
	// measurement mode they go by count; reservation identities are kept at
	// least releaseWindow in both.
	for _, measure := range []bool{true, false} {
		checkouts, stock := &orders{measure: measure}, &inventory{measure: measure}
		checkouts.reset()
		stock.reset()
		want := keyLife
		if measure {
			want = 0
		}
		if checkouts.recent.life != want || stock.recent.life != releaseWindow {
			t.Fatalf("measure=%v: checkout keys kept %v, reservations %v", measure, checkouts.recent.life, stock.recent.life)
		}
	}
	// A measurement run never refuses a checkout for holding too many: past
	// four times the bound of young identities it has forgotten the oldest.
	d := &orders{measure: true}
	d.reset()
	for i := range 4*measureKeys + 1 {
		d.recent.add(fmt.Sprint(i), 1, start)
		if d.recent.full() {
			t.Fatalf("measurement memory full after %d young identities", i+1)
		}
	}
	if held := d.recent.held(); held < measureKeys || held >= 2*measureKeys {
		t.Fatalf("measurement memory holds %d identities, want the newest %d to %d", held, measureKeys, 2*measureKeys-1)
	}

	// With a life, a key is kept past the count until it is old enough, and
	// a full memory refuses rather than forgets.
	young := arrivals{limit: 2, life: time.Hour, maxBytes: keptBytes}
	for i := range 7 {
		if old := young.add(fmt.Sprint(i), 1, start); old != nil {
			t.Fatalf("forgot %v before they were an hour old", old)
		}
	}
	if young.full() {
		t.Fatal("seven keys under a limit of two fill the memory")
	}
	young.add("7", 1, start)
	if !young.full() {
		t.Fatal("eight young keys under a limit of two do not fill the memory")
	}
	if old := young.expire(start.Add(time.Hour), 0); strings.Join(old, "") != "01" || young.full() {
		t.Fatalf("an hour later forgot %v", old)
	}

	stock := &inventory{measure: true}
	stock.reset()
	// Releases of reservations never made leave tombstones that are
	// forgotten by the same count once releaseWindow has passed, which life
	// zero stands for here, so Inventory stays bounded.
	stock.recent.life = 0
	for i := range 3 * measureKeys {
		stock.release(fmt.Sprintf("never-reserved-%06d", i))
	}
	if len(stock.reservations) > 2*measureKeys {
		t.Fatalf("%d tombstones kept, bound %d", len(stock.reservations), 2*measureKeys)
	}
}

// A reset releases every held reservation into a tombstone. Cycles of holds
// and resets keep the key memory within twice its count once the earlier
// tombstones are older than releaseWindow, and the tombstones of each reset
// still refuse a prepare delayed past it.
func TestResetTombstonesStayBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stock := &inventory{measure: true}
		stock.reset()
		body := `{"merchant":"MER-005","items":[{"item":"ITM-501","quantity":1}]}`
		for cycle := range 4 {
			for i := range measureKeys {
				stock.reservations[fmt.Sprintf("reset-hold-%d-%06d", cycle, i)] = reservation{state: reservationHeld}
			}
			stock.reset()
			request := httptest.NewRequest(http.MethodPost, "/internal/reservations", strings.NewReader(body))
			request.Header.Set("Idempotency-Key", fmt.Sprintf("reset-hold-%d-%06d", cycle, measureKeys-1))
			request.Header.Set(ownerHeader, firstOwner)
			if answer := stock.reserve(request, []byte(body)); answer.status != http.StatusConflict {
				t.Fatalf("cycle %d: delayed prepare after the reset answered %d", cycle, answer.status)
			}
			if err := timetest.Elapse(t.Context(), 2*releaseWindow); err != nil {
				t.Fatal(err)
			}
		}
		if held := stock.recent.held(); held >= 2*measureKeys || len(stock.reservations) >= 2*measureKeys {
			t.Fatalf("after four cycles: %d keys remembered, %d reservations, bound %d", held, len(stock.reservations), 2*measureKeys)
		}
	})
}
