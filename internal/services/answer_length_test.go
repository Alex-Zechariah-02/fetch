// The wire form of every answer: its length, no chunks and one newline.

package services

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAnswerHasItsLength reads each answer over a real connection: it carries
// Content-Length, is never chunked and ends in exactly one newline.
func TestAnswerHasItsLength(t *testing.T) {
	t.Parallel()
	secrets := newSecrets()
	inventory := newService(t, Config{Name: "inventory", Keys: secrets.keys("inventory")})
	stock := httptest.NewServer(inventory)
	t.Cleanup(stock.Close)
	orders := newService(t, Config{Name: "orders", Keys: secrets.keys("orders"), InventoryURL: stock.URL, Measure: true})
	server := httptest.NewServer(orders)
	t.Cleanup(server.Close)
	control := httptest.NewServer(orders.Control(secrets.control))
	t.Cleanup(control.Close)

	client := server.Client()
	call := func(method, url, body string, headers map[string]string) (*http.Response, []byte) {
		r, err := http.NewRequest(method, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range headers {
			r.Header.Set(name, value)
		}
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, data
	}
	check := func(name string, resp *http.Response, length int64) {
		if len(resp.TransferEncoding) != 0 {
			t.Fatalf("%s is sent with transfer encoding %v, want none", name, resp.TransferEncoding)
		}
		if resp.ContentLength != length {
			t.Fatalf("%s answers Content-Length %d, want %d", name, resp.ContentLength, length)
		}
	}
	end := func(name string, body []byte) {
		if len(body) == 0 || body[len(body)-1] != '\n' || len(body) > 1 && body[len(body)-2] == '\n' {
			t.Fatalf("%s does not end in exactly one newline", name)
		}
	}

	// A page of orders large enough that an answer without its length chunks.
	page, pageBody := call(http.MethodGet, server.URL+"/orders?limit=100", "", map[string]string{"X-Gateway-Subject": "ops-01", "X-Gateway-Roles": "OPERATIONS"})
	if page.StatusCode != http.StatusOK || len(pageBody) <= 16<<10 {
		t.Fatalf("a page of orders: %d, %d bytes", page.StatusCode, len(pageBody))
	}
	check("a page of orders", page, int64(len(pageBody)))
	end("a page of orders", pageBody)

	refusal, refusalBody := call(http.MethodGet, server.URL+"/nowhere", "", nil)
	if refusal.StatusCode != http.StatusNotFound {
		t.Fatalf("a 404 refusal: %d %s", refusal.StatusCode, refusalBody)
	}
	check("a 404 refusal", refusal, int64(len(refusalBody)))
	end("a 404 refusal", refusalBody)

	head, headBody := call(http.MethodHead, server.URL+"/nowhere", "", nil)
	if head.StatusCode != http.StatusNotFound {
		t.Fatalf("an answer to HEAD: %d", head.StatusCode)
	}
	check("an answer to HEAD", head, int64(len(refusalBody)))
	if len(headBody) != 0 {
		t.Fatalf("an answer to HEAD carries a body of %d bytes", len(headBody))
	}

	receipts, receiptsBody := call(http.MethodGet, control.URL+"/receipts", "", map[string]string{"Authorization": "Bearer " + string(secrets.control)})
	if receipts.StatusCode != http.StatusOK {
		t.Fatalf("the receipts in measurement mode: %d %s", receipts.StatusCode, receiptsBody)
	}
	check("the receipts in measurement mode", receipts, int64(len(receiptsBody)))
	end("the receipts in measurement mode", receiptsBody)

	headers := map[string]string{"Content-Type": "application/json", "X-Gateway-Subject": "cust-003", "X-Gateway-Roles": "CUSTOMER", "Idempotency-Key": "checkout-its-length-1"}
	placed, placedBody := call(http.MethodPost, server.URL+"/orders", checkoutBody, headers)
	if placed.StatusCode != http.StatusCreated {
		t.Fatalf("a checkout: %d %s", placed.StatusCode, placedBody)
	}
	check("a checkout", placed, int64(len(placedBody)))
	end("a checkout", placedBody)
	repeated, repeatedBody := call(http.MethodPost, server.URL+"/orders", checkoutBody, headers)
	if repeated.StatusCode != http.StatusCreated {
		t.Fatalf("the repeat of a checkout: %d %s", repeated.StatusCode, repeatedBody)
	}
	check("the repeat of a checkout", repeated, int64(len(repeatedBody)))
	if string(repeatedBody) != string(placedBody) {
		t.Fatalf("the repeat's bytes %q differ from the first answer's %q", repeatedBody, placedBody)
	}
}
