// signAll's refusal handling: once one sign-in is refused, no further
// sign-in is sent, however late a worker would send it.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSignAllSendsNoSignInAfterARefusal(t *testing.T) {
	t.Parallel()
	var everyone []*signer
	for n := range 9 {
		everyone = append(everyone, &signer{ID: fmt.Sprintf("s%d", n), email: fmt.Sprintf("s%d@fetch.test", n)})
	}
	// The first eight sign-ins are held until all eight arrived; then s0 is
	// refused while the other seven stay held, so every worker is busy. halt
	// frees every held handler when the test ends early.
	var arrived atomic.Int32
	all := make(chan struct{})
	release := make(chan struct{})
	stop := make(chan struct{})
	halt := sync.OnceFunc(func() { close(stop) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Email string }
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "refused", http.StatusBadRequest)
			return
		}
		if arrived.Add(1) == 8 {
			close(all)
		}
		if !wait(all, stop) {
			return
		}
		if body.Email == everyone[0].email {
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		if !wait(release, stop) {
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"token": "t", "expires_at": time.Now().Add(maxTokenTTL), "user": map[string]string{"email": body.Email}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	defer halt()
	// The client counts every sign-in before it is sent, one whose connection
	// fails too: a ninth is one sent after the refusal.
	read := make(chan struct{})
	late := make(chan struct{})
	client := server.Client()
	client.Transport = &refusalWatch{RoundTripper: client.Transport, read: sync.OnceFunc(func() { close(read) }), late: sync.OnceFunc(func() { close(late) })}
	result := make(chan error, 1)
	go func() {
		_, err := signAll(client, server.URL, everyone)
		result <- err
	}()
	// The refused worker records the refusal once it has closed the reply. The
	// other seven stay held a second longer, so that worker, the only free one,
	// takes sign-in nine before them and must skip it.
	select {
	case <-read:
	case <-time.After(30 * time.Second):
		halt()
		t.Fatalf("the refused reply was never read: %v", <-result)
	}
	select {
	case <-late:
	case <-time.After(time.Second):
	}
	close(release)
	var failure signFailure
	if err := <-result; err == nil || !errors.As(err, &failure) || failure.id != "s0" {
		t.Fatalf("a refused sign-in did not fail the file: %v", err)
	}
	// signAll has returned, so each sign-in it sent was counted, one sent after
	// the refusal however late.
	select {
	case <-late:
		t.Error("a sign-in was sent after another was refused")
	default:
	}
}

// wait says whether open closed before stop did.
func wait(open, stop <-chan struct{}) bool {
	select {
	case <-open:
		return true
	case <-stop:
		return false
	}
}

// refusalWatch counts each request before sending it and calls late on the
// ninth, and calls read once the client closes a refused (403) reply.
type refusalWatch struct {
	http.RoundTripper
	sent atomic.Int32
	read func()
	late func()
}

func (w *refusalWatch) RoundTrip(r *http.Request) (*http.Response, error) {
	if w.sent.Add(1) > 8 {
		w.late()
	}
	response, err := w.RoundTripper.RoundTrip(r)
	if err == nil && response.StatusCode == http.StatusForbidden {
		response.Body = closeWatch{ReadCloser: response.Body, closed: w.read}
	}
	return response, err
}

// closeWatch is a reply body that calls closed after it is closed.
type closeWatch struct {
	io.ReadCloser
	closed func()
}

func (c closeWatch) Close() error {
	err := c.ReadCloser.Close()
	c.closed()
	return err
}
