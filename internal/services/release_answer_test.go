// A release answer with no readable held member is no answer: the wallet
// refund and the pending release stay, and the compensation worker retries,
// until an answer that names held settles them.

package services

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"
)

func TestMalformedReleaseAnswerKeepsRefundPending(t *testing.T) {
	t.Parallel()
	// answering starts Orders against an Inventory whose release answers
	// report their call number on calls, write the next body once proceed
	// lets them go, then releases key-1's refund; it returns cust-001's
	// wallet as seeded.
	answering := func(t *testing.T, bodies []string) (*orders, chan int, chan struct{}, int64) {
		calls := make(chan int, len(bodies)+1)
		proceed := make(chan struct{})
		var mu sync.Mutex
		count := 0
		d, _ := releaseServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) bool {
			mu.Lock()
			n := count
			count++
			mu.Unlock()
			calls <- n
			<-proceed
			w.WriteHeader(http.StatusOK)
			if _, err := w.Write([]byte(bodies[min(n, len(bodies)-1)])); err != nil {
				t.Errorf("answer %d: %v", n+1, err)
			}
			return false
		})
		// A failed check stops the answers so server.Close never waits on one.
		t.Cleanup(func() { close(proceed) })
		var wallet int64
		d.locked(func() {
			d.refunds["key-1"] = refund{"cust-001", 100}
			wallet = d.wallets["cust-001"]
		})
		d.workers.Go(func() {
			d.locked(func() { d.release(context.Background(), "key-1", time.Now().Add(cleanupTimeout)) })
		})
		return d, calls, proceed, wallet
	}
	t.Run("malformed", func(t *testing.T) {
		t.Parallel()
		d, calls, proceed, wallet := answering(t, []string{
			"not json",
			`{}`,
			`{"released": true, "held": "yes"}`,
			`{"released": true, "held": true, "known": true}`,
		})
		for i := range 4 {
			select {
			case n := <-calls:
				if n != i {
					t.Fatalf("call %d, want %d", n+1, i+1)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("release call %d never reached Inventory", i+1)
			}
			if i == 0 {
				proceed <- struct{}{}
				continue
			}
			d.locked(func() {
				if _, ok := d.refunds["key-1"]; !ok {
					t.Error("an unreadable answer dropped the refund")
				}
				if _, ok := d.pendingRelease["key-1"]; !ok {
					t.Error("an unreadable answer dropped the pending release")
				}
				if got := d.wallets["cust-001"]; got != wallet {
					t.Errorf("wallet %d after call %d, want unchanged %d", got, i+1, wallet)
				}
			})
			proceed <- struct{}{}
		}
		awaitIdle(t, d)
		d.locked(func() {
			if got := d.wallets["cust-001"]; got != wallet+100 {
				t.Errorf("wallet %d, want %d", got, wallet+100)
			}
			if _, ok := d.refunds["key-1"]; ok {
				t.Error("a held answer kept the refund")
			}
			if _, ok := d.pendingRelease["key-1"]; ok {
				t.Error("a held answer kept the pending release")
			}
		})
	})
	t.Run("not-held", func(t *testing.T) {
		t.Parallel()
		d, calls, proceed, wallet := answering(t, []string{`{"released": true, "held": false, "known": true}`})
		select {
		case <-calls:
		case <-time.After(5 * time.Second):
			t.Fatal("the release call never reached Inventory")
		}
		proceed <- struct{}{}
		awaitIdle(t, d)
		d.locked(func() {
			if got := d.wallets["cust-001"]; got != wallet {
				t.Errorf("wallet %d, want unchanged %d", got, wallet)
			}
			if _, ok := d.refunds["key-1"]; ok {
				t.Error("a not-held answer kept the refund")
			}
			if _, ok := d.pendingRelease["key-1"]; ok {
				t.Error("a not-held answer kept the pending release")
			}
		})
	})
	t.Run("known-missing", func(t *testing.T) {
		t.Parallel()
		d, calls, proceed, wallet := answering(t, []string{
			`{"released": true, "held": false}`,
			`{"released": true, "held": false, "known": true}`,
		})
		for i := range 2 {
			select {
			case n := <-calls:
				if n != i {
					t.Fatalf("call %d, want %d", n+1, i+1)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("release call %d never reached Inventory", i+1)
			}
			if i == 0 {
				proceed <- struct{}{}
				continue
			}
			d.locked(func() {
				if _, ok := d.refunds["key-1"]; !ok {
					t.Error("an answer without known dropped the refund")
				}
				if _, ok := d.pendingRelease["key-1"]; !ok {
					t.Error("an answer without known dropped the pending release")
				}
				if got := d.wallets["cust-001"]; got != wallet {
					t.Errorf("wallet %d after call %d, want unchanged %d", got, i+1, wallet)
				}
			})
			proceed <- struct{}{}
		}
		awaitIdle(t, d)
		d.locked(func() {
			if got := d.wallets["cust-001"]; got != wallet {
				t.Errorf("wallet %d, want unchanged %d", got, wallet)
			}
			if _, ok := d.refunds["key-1"]; ok {
				t.Error("a not-held answer with known kept the refund")
			}
			if _, ok := d.pendingRelease["key-1"]; ok {
				t.Error("a not-held answer with known kept the pending release")
			}
		})
	})
}
