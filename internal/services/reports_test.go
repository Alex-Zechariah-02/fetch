// Reports: the contract answers over live orders, a caller's cancellation
// kept apart from an Orders outage, and platform reports gated by the
// gateway's permission.

package services

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// seedWindow is a report window that covers the whole seed and today.
func seedWindow() string {
	return "from=" + seedDay.AddDate(0, 0, -historyDays-1).Format(time.DateOnly) + "&to=" + seedDay.AddDate(0, 0, 1).Format(time.DateOnly)
}

func TestReportsContractAndLiveOrders(t *testing.T) {
	_, orderService := newCommerce(t)
	server := httptest.NewServer(orderService)
	defer server.Close()
	reportService := newService(t, Config{Name: "reports", Keys: reportsKeys(orderService), OrdersURL: server.URL})
	for _, tc := range []struct{ path, subject, roles string }{
		{"/reports/merchant?" + seedWindow(), "merchant-001", "MERCHANT"},
		{"/reports/summary?" + seedWindow(), "ops-01", "OPERATIONS"},
		{"/reports/sales?" + seedWindow(), "ops-01", "OPERATIONS"},
		{"/reports/top-items?" + seedWindow() + "&limit=3", "ops-01", "OPERATIONS"},
	} {
		w := serviceRequest(reportService, fixture{method: "GET", path: tc.path, subject: tc.subject, roles: tc.roles})
		if w.Code != http.StatusOK || w.Header().Get("X-Service") != "reports" {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body)
		}
	}
	// Without from, the window is the 90 days ending at to, whatever today is.
	w := serviceRequest(reportService, fixture{method: "GET", path: "/reports/summary?to=2026-03-31", subject: "ops-01", roles: "OPERATIONS"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"from":"2026-01-01"`) {
		t.Errorf("to without from: %d %s", w.Code, w.Body)
	}
	for _, path := range []string{"/reports/summary?from=2026-02-30", "/reports/summary?from=2026-10-31&to=2026-10-01", "/reports/top-items?limit=101", "/reports/sales?from=x&from=y"} {
		w := serviceRequest(reportService, fixture{method: "GET", path: path, subject: "ops-01", roles: "OPERATIONS"})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_query") {
			t.Errorf("query %s: %d %s", path, w.Code, w.Body)
		}
	}
	read := func() (int, int64) {
		w := serviceRequest(reportService, fixture{method: "GET", path: "/reports/summary?" + seedWindow(), subject: "ops-01", roles: "OPERATIONS"})
		var result struct {
			Orders  int
			Revenue int64 `json:"revenue_sen"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("summary: %d %s", w.Code, w.Body)
		}
		return result.Orders, result.Revenue
	}
	before, revenue := read()
	// Without dates the window is the 90 days ending today; it must hold
	// every seed order, so the seed can never outgrow it silently.
	w = serviceRequest(reportService, fixture{method: "GET", path: "/reports/summary", subject: "ops-01", roles: "OPERATIONS"})
	var quarter struct {
		Orders int `json:"orders"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &quarter) != nil || quarter.Orders != before {
		t.Fatalf("default window holds %d orders, the seed window %d", quarter.Orders, before)
	}
	w = serviceRequest(orderService, fixture{method: "POST", path: "/orders", body: checkoutBody, subject: "cust-003", roles: "CUSTOMER", key: "reports-live-checkout"})
	if w.Code != http.StatusCreated {
		t.Fatalf("live order: %d %s", w.Code, w.Body)
	}
	after, total := read()
	if after != before+1 || total != revenue+5380 {
		t.Fatalf("live aggregation: count %d -> %d, revenue %d -> %d", before, after, revenue, total)
	}
}

// A caller that cancels is recorded as a cancellation, never as an Orders
// outage, while a real Orders failure is still reported as one.
func TestReportsRecordCallerCancellation(t *testing.T) {
	_, orderService := newCommerce(t)
	server := httptest.NewServer(orderService)
	reportService := newService(t, Config{Name: "reports", Keys: reportsKeys(orderService), OrdersURL: server.URL})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := httptest.NewRequest(http.MethodGet, "/reports/summary", nil).WithContext(ctx)
	request.Header.Set("X-Gateway-Subject", "ops-01")
	request.Header.Set("X-Gateway-Roles", "OPERATIONS")
	recorder := httptest.NewRecorder()
	reportService.ServeHTTP(recorder, request)
	if recorder.Code != 499 {
		t.Fatalf("caller cancellation: %d %s", recorder.Code, recorder.Body)
	}
	server.Close()
	outage := serviceRequest(reportService, fixture{method: "GET", path: "/reports/summary", subject: "ops-01", roles: "OPERATIONS"})
	if outage.Code != http.StatusServiceUnavailable || !strings.Contains(outage.Body.String(), "orders_unavailable") {
		t.Fatalf("Orders outage: %d %s", outage.Code, outage.Body)
	}
	list, _ := controlReceipts(t, reportService)
	statuses := []int{}
	for _, receipt := range list {
		statuses = append(statuses, receipt.Status)
	}
	if !slices.Equal(statuses, []int{499, http.StatusServiceUnavailable}) {
		t.Fatalf("receipt statuses %v, want cancellation 499 then outage 503", statuses)
	}
}

func TestPlatformReportsHonorGatewayPermission(t *testing.T) {
	_, orderService := newCommerce(t)
	server := httptest.NewServer(orderService)
	defer server.Close()
	reportService := newService(t, Config{Name: "reports", Keys: reportsKeys(orderService), OrdersURL: server.URL})
	for _, caller := range []struct{ subject, roles string }{{"cust-001", "CUSTOMER"}, {"rider-01", "RIDER"}, {"merchant-001", "MERCHANT"}, {"support-01", "SUPPORT"}, {"ops-01", "OPERATIONS"}} {
		for _, path := range []string{"/reports/summary", "/reports/sales", "/reports/top-items"} {
			response := serviceRequest(reportService, fixture{method: "GET", path: path, subject: caller.subject, roles: caller.roles})
			if response.Code != http.StatusOK {
				t.Errorf("gateway-permitted %s %s: %d", caller.roles, path, response.Code)
			}
		}
	}
	if response := serviceRequest(reportService, fixture{method: "GET", path: "/reports/summary", roles: "OPERATIONS"}); response.Code != http.StatusNotFound {
		t.Fatal("Reports accepted missing forwarded identity")
	}
	if response := serviceRequest(reportService, fixture{method: "GET", path: "/reports/merchant", subject: "cust-001", roles: "CUSTOMER"}); response.Code != http.StatusNotFound {
		t.Fatal("customer acquired an unowned merchant report")
	}
	for _, owner := range []struct{ subject, merchant string }{{"merchant-001", "MER-001"}, {"merchant-005", "MER-005"}} {
		response := serviceRequest(reportService, fixture{method: "GET", path: "/reports/merchant", subject: owner.subject, roles: "MERCHANT"})
		var view struct {
			Merchant string `json:"merchant"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || view.Merchant != owner.merchant {
			t.Fatal("merchant report did not retain store ownership")
		}
	}
}

// The top-items report's default page is the contract's own fact: the value
// the service uses must be the default the contract publishes.
func TestTopItemsDefaultIsPublished(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "openapi", "reports.openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	_, block, found := strings.Cut(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n  /reports/top-items:\n    get:\n")
	if !found {
		t.Fatal("the reports contract names no GET /reports/top-items")
	}
	published := ""
	for _, item := range parameterItem.Split(block[:sectionEnd(block, 4)], -1)[1:] {
		if name := parameterName.FindStringSubmatch(item); name != nil && name[1] == "limit" {
			_, after, _ := strings.Cut(item, "\n            default: ")
			published, _, _ = strings.Cut(after, "\n")
		}
	}
	if published != strconv.Itoa(topItems) {
		t.Fatalf("the contract publishes a default limit of %q; the service's is %d", published, topItems)
	}
}
