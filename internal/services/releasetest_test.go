// Stand-ins for Inventory's side of a release, over a real connection or in a
// synctest bubble, and the waits for what Orders released.

package services

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// atOnce is an Inventory transport that answers every call at once, so a
// synctest bubble's clock never waits on a real connection.
type atOnce func(*http.Request) (*http.Response, error)

func (f atOnce) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// releases counts the keys a stand-in Inventory released, and signals each.
type releases struct {
	mu      sync.Mutex
	keys    map[string]int
	changed chan struct{}
}

func (r *releases) add(key string) {
	r.mu.Lock()
	r.keys[key]++
	r.mu.Unlock()
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func (r *releases) count(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keys[key]
}

// answerReleased answers a release as Inventory does when the release freed
// no held stock: 200 with readable held and known members.
func answerReleased(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(`{"released": true, "held": false, "known": true}`)); err != nil {
		t.Errorf("answering a release: %v", err)
	}
}

// releaseAnswers is a stand-in Inventory whose answer to each release is
// decided by answer; it counts every key it released with answerReleased.
func releaseAnswers(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, key string) bool) (http.HandlerFunc, *releases) {
	released := &releases{keys: map[string]int{}, changed: make(chan struct{}, 1)}
	return func(w http.ResponseWriter, r *http.Request) {
		key, found := strings.CutPrefix(r.URL.Path, "/internal/reservations/")
		if r.Method != http.MethodDelete || !found {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !answer(w, r, key) {
			return
		}
		released.add(key)
		answerReleased(t, w)
	}, released
}

// releaseServer is Orders beside releaseAnswers on a real connection.
func releaseServer(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, key string) bool) (*orders, *releases) {
	t.Helper()
	handler, released := releaseAnswers(t, answer)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return releaseOrders(t, server.URL), released
}

// releaseBubble is releaseServer without a connection, for a synctest bubble:
// how busy the host is decides nothing. answer must return once the request's
// context ends.
func releaseBubble(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, key string) bool) (*orders, *releases) {
	t.Helper()
	handler, released := releaseAnswers(t, answer)
	d := releaseOrders(t, unusedOrders)
	d.inventory.http.Transport = atOnce(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		handler(w, r)
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		return w.Result(), nil
	})
	return d, released
}

// pipes is a listener whose connections are in-process pipes, which a
// synctest bubble's clock can wait on.
type pipes struct {
	dialled chan net.Conn
	closed  chan struct{}
	once    sync.Once
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case conn := <-p.dialled:
		return conn, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipes) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *pipes) Addr() net.Addr { return &net.TCPAddr{} }

func (p *pipes) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case p.dialled <- server:
		return client, nil
	case <-p.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// releasePiped is releaseServer for a synctest bubble: Orders' own HTTP
// transport, with its connection limits, over pipes instead of the host's
// network.
func releasePiped(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, key string) bool) (*orders, *releases) {
	t.Helper()
	handler, released := releaseAnswers(t, answer)
	listener := &pipes{dialled: make(chan net.Conn), closed: make(chan struct{})}
	server := httptest.NewUnstartedServer(handler)
	if err := server.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	d := releaseOrders(t, unusedOrders)
	transport, ok := d.inventory.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("the Inventory client's transport is %T", d.inventory.http.Transport)
	}
	transport.DialContext = listener.dial
	return d, released
}

func releaseOrders(t *testing.T, inventory string) *orders {
	t.Helper()
	s := newService(t, Config{Name: "orders", Keys: testKeys("orders"), InventoryURL: inventory})
	d, ok := s.data.(*orders)
	if !ok {
		t.Fatalf("orders data is %T", s.data)
	}
	return d
}

// awaitRelease fails t unless key is released within limit.
func awaitRelease(t *testing.T, released *releases, key string, limit time.Duration) {
	t.Helper()
	deadline := time.After(limit)
	for released.count(key) == 0 {
		select {
		case <-released.changed:
		case <-deadline:
			t.Fatalf("%s was not released within %v", key, limit)
		}
	}
}

// awaitIdle fails t unless the compensation worker, and every release it
// started, ends within five seconds. Nothing may pend meanwhile.
func awaitIdle(t *testing.T, d *orders) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		d.workers.Wait()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the compensation worker did not end")
	}
}
