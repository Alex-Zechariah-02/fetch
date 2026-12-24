// signAll's refusal handling: once one sign-in is refused, no further
// sign-in is sent.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// roundTrip answers a client's requests in memory: a goroutine that waits on a
// real connection never counts as blocked for synctest.Wait.
type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSignAllSendsNoSignInAfterARefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var everyone []*signer
		for n := range signLimit + 1 {
			everyone = append(everyone, &signer{ID: fmt.Sprintf("s%d", n), email: fmt.Sprintf("s%d@fetch.test", n)})
		}
		var sent atomic.Int32
		refuse := make(chan struct{})
		release := make(chan struct{})
		// Never fires: the bubble's clock stands still while the test waits for these requests.
		client := &http.Client{Timeout: time.Minute, Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
			sent.Add(1)
			var body struct{ Email string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				return nil, err
			}
			if body.Email == everyone[0].email {
				<-refuse
				return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody}, nil
			}
			<-release
			reply := marshal(map[string]any{"token": "t", "expires_at": time.Now().Add(maxTokenTTL), "user": map[string]string{"email": body.Email}})
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(reply)))}, nil
		})}
		result := make(chan error, 1)
		go func() {
			_, err := signAll(client, "http://accounts.test", everyone)
			result <- err
		}()
		synctest.Wait()
		if got := sent.Load(); got != signLimit {
			t.Errorf("%d sign-ins in flight, want %d", got, signLimit)
		}
		// The refused worker is the only free one: it takes the last sign-in and must skip it.
		close(refuse)
		synctest.Wait()
		if got := sent.Load(); got != signLimit {
			t.Errorf("%d sign-ins sent after a refusal, want %d", got, signLimit)
		}
		close(release)
		var failure signFailure
		if err := <-result; !errors.As(err, &failure) || failure.id != "s0" {
			t.Errorf("a refused sign-in did not fail the file: %v", err)
		}
		if got := sent.Load(); got != signLimit {
			t.Errorf("%d sign-ins sent once the others ended, want %d", got, signLimit)
		}
	})
}
