// The image health check probes every service at once, so five slow answers
// still fit the five seconds Docker gives the whole probe; prepare's wait for
// the gateway ends at its deadline even when a probe stalls.

package main

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestHealthProbesServicesTogether(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var list []demoService
		names := map[string]string{}
		for i := range 5 {
			service := demoService{name: fmt.Sprintf("service%d", i), control: fmt.Sprintf("127.0.0.1:%d", 9601+i)}
			list = append(list, service)
			names[service.control] = service.name
		}
		var asked atomic.Int32
		release := make(chan struct{})
		// Never fires: the bubble's clock stands still while the probes wait.
		client := &http.Client{Timeout: time.Minute, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			asked.Add(1)
			<-release
			return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{"X-Service": {names[r.URL.Host]}}, Body: http.NoBody}, nil
		})}
		result := make(chan error, 1)
		go func() { result <- probe(client, list) }()
		synctest.Wait()
		if got := asked.Load(); got != 5 {
			t.Errorf("%d probes wait for their answers, want all 5 at once", got)
		}
		close(release)
		if err := <-result; err != nil {
			t.Error(err)
		}
	})
}

func TestAdminWaitEndsAtItsDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		// The client's own limit, longer than the rest of the wait, must not be what ends the stalled probe.
		client := &http.Client{Timeout: adminWait, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			if time.Since(began) < adminWait-2*time.Second {
				return &http.Response{StatusCode: http.StatusInternalServerError, Body: http.NoBody}, nil
			}
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		if _, err := awaitAdmin(&adminClient{origin: "http://admin.test", client: client}); err == nil {
			t.Error("awaitAdmin returned no error while its last probe was still stalled")
		}
		if elapsed := time.Since(began); elapsed != adminWait {
			t.Errorf("awaitAdmin took %v, want %v", elapsed, adminWait)
		}
	})
}
