// The demo's front server: the shop answers a plain request and refuses a
// header block past the bound it shares with the services.

package main

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestShopRefusesLongHeaders(t *testing.T) {
	t.Parallel()
	site, err := loadWebsite(fstest.MapFS{"index.html": {Data: []byte("test page")}})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- serveWebsite(ctx, listener, site) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("serveWebsite: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("serveWebsite did not stop")
		}
	})
	// One connection per request: a spare one would hold the stop for 5 s.
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	origin := "http://" + listener.Addr().String()
	answer, err := client.Get(origin + "/")
	if err != nil {
		t.Fatal(err)
	}
	if err := answer.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("GET /: %d", answer.StatusCode)
	}
	long, err := http.NewRequest(http.MethodGet, origin+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	long.Header.Set("X-Long", strings.Repeat("x", 80<<10))
	refused, err := client.Do(long)
	if err != nil {
		t.Fatal(err)
	}
	if err := refused.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if refused.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("GET / with an 80 KiB header: %d", refused.StatusCode)
	}
}
