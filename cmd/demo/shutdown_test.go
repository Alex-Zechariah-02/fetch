// The Fetch website stop: a failed shutdown is reported, and an answer still
// running past the stop bound is cut off rather than left running.

package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// failingListener closes its listener but reports err, so Shutdown has a failure to return.
type failingListener struct {
	net.Listener
	err       error
	accepting chan<- struct{}
}

func (l failingListener) Accept() (net.Conn, error) {
	select {
	case l.accepting <- struct{}{}:
	default:
	}
	return l.Listener.Accept()
}

func (l failingListener) Close() error {
	return errors.Join(l.Listener.Close(), l.err)
}

func TestServeWebsiteReportsAFailedShutdown(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("listener close failed")
	accepting := make(chan struct{}, 1)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	finished := make(chan error, 1)
	go func() {
		finished <- serveWebsite(ctx, failingListener{Listener: listener, err: failed, accepting: accepting}, http.NotFoundHandler())
	}()
	select {
	case <-accepting:
	case <-time.After(2 * time.Second):
		t.Fatal("the website never accepted")
	}
	stop()
	select {
	case err := <-finished:
		if !errors.Is(err, failed) {
			t.Fatalf("failed shutdown: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the website never stopped")
	}
}

// piped accepts the one connection of a test. A pipe in place of a socket lets the
// bubble's clock run while the website waits for its answer.
type piped struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (p *piped) Accept() (net.Conn, error) {
	select {
	case conn := <-p.conn:
		return conn, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *piped) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *piped) Addr() net.Addr { return &net.TCPAddr{} }

func TestServeWebsiteCutsOffAnswersThatOutlastTheStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			<-release
		})
		listener := &piped{conn: make(chan net.Conn, 1), closed: make(chan struct{})}
		client, server := net.Pipe()
		listener.conn <- server
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		finished := make(chan error, 1)
		go func() { finished <- serveWebsite(ctx, listener, slow) }()
		if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: shop\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		answer := bufio.NewReader(client)
		if line, err := answer.ReadString('\n'); err != nil || !strings.HasPrefix(line, "HTTP/1.1 200") {
			t.Fatalf("the answer never started: %q (%v)", line, err)
		}
		// The server ends the held answer by closing its connection.
		read := make(chan error, 1)
		go func() {
			_, err := io.Copy(io.Discard, answer)
			read <- err
		}()
		began := time.Now()
		stop()
		if err := <-finished; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("an answer past the stop bound: %v", err)
		}
		if waited := time.Since(began); waited != 5*time.Second {
			t.Errorf("the website stopped after %v, want 5s", waited)
		}
		t.Logf("the held answer ended (read error: %v)", <-read)
		close(release)
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
}
