// The image health check probes every service at once, so five slow answers
// still fit the five seconds Docker gives the whole probe.

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealthProbesServicesTogether(t *testing.T) {
	// Serial: replaces the package's service list for the duration of the test.
	saved := fetchServices
	t.Cleanup(func() { fetchServices = saved })
	fetchServices = nil
	for i := range 5 {
		name := fmt.Sprintf("service%d", i)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 1.5 s an answer: inside the 2 s bound, but five in turn exceed Docker's 5 s.
			select {
			case <-time.After(1500 * time.Millisecond):
			case <-r.Context().Done():
				return
			}
			w.Header().Set("X-Service", name)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(server.Close)
		fetchServices = append(fetchServices, demoService{name: name, control: strings.TrimPrefix(server.URL, "http://")})
	}
	start := time.Now()
	if err := health(nil); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("five answers of 1.5 s took %v: the probes ran one after another", elapsed)
	}
}

func TestAdminWaitEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	start := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if time.Since(start) < adminWait-2*time.Second {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	admin := &adminClient{origin: server.URL, client: &http.Client{Timeout: 30 * time.Second}}
	began := time.Now()
	_, err := awaitAdmin(admin)
	elapsed := time.Since(began)
	if err == nil {
		t.Fatal("awaitAdmin returned no error while its last probe was still stalled")
	}
	if elapsed > adminWait+3*time.Second {
		t.Fatalf("awaitAdmin took %v, above adminWait + 3 s: a stalled probe outlived the wait", elapsed)
	}
}
