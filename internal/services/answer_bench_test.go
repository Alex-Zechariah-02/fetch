// What an answer costs over real connections, directly and behind a proxy that
// flushes as the gateway does.

package services

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"
)

// filled is an Orders service that holds count orders after its seed, each like a
// seeded one, and all delivered but for what change makes of them.
func filled(b *testing.B, count int, change func(n int, order *Order)) *Service {
	b.Helper()
	s, err := New(b.Context(), Config{Name: "orders", Keys: newSecrets().keys("orders"), InventoryURL: "http://127.0.0.1:1", Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(s.close)
	data, ok := s.data.(*orders)
	if !ok {
		b.Fatalf("orders data is %T", s.data)
	}
	seed := data.list[0]
	for n := range count {
		order := seed
		order.ID, order.Status, order.Rider = fmt.Sprintf("ORD-%d", 100000+n), orderDelivered, nil
		change(n, &order)
		data.list = append(data.list, order)
	}
	data.reindex()
	return s
}

// BenchmarkAnswer reads a page of 20 orders, about 16 KiB.
func BenchmarkAnswer(b *testing.B) {
	service := httptest.NewServer(filled(b, 100, func(int, *Order) {}))
	b.Cleanup(service.Close)
	target, err := url.Parse(service.URL)
	if err != nil {
		b.Fatal(err)
	}
	proxy := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite:       func(r *httputil.ProxyRequest) { r.SetURL(target) },
		FlushInterval: 100 * time.Millisecond,
	})
	b.Cleanup(proxy.Close)
	client := &http.Client{Timeout: 10 * time.Second}
	for _, tc := range []struct{ name, address string }{{"direct", service.URL}, {"proxied", proxy.URL}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var size int64
			for b.Loop() {
				r, err := http.NewRequestWithContext(b.Context(), http.MethodGet, tc.address+"/orders?limit=20", nil)
				if err != nil {
					b.Fatal(err)
				}
				r.Header.Set("X-Gateway-Subject", "admin-001")
				r.Header.Set("X-Gateway-Roles", "ADMIN")
				answer, err := client.Do(r)
				if err != nil {
					b.Fatal(err)
				}
				size, err = io.Copy(io.Discard, answer.Body)
				if err != nil || answer.StatusCode != http.StatusOK {
					b.Fatalf("answer %d (%v)", answer.StatusCode, err)
				}
				if err := answer.Body.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(size), "body-B")
		})
	}
}
