// The Fetch website stop: a failed shutdown is reported, and an answer still
// running past the stop bound is cut off rather than left running.

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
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

func TestServeWebsiteCutsOffAnswersThatOutlastTheStop(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
			return
		}
		close(started)
		<-release
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	finished := make(chan error, 1)
	go func() {
		finished <- serveWebsite(ctx, listener, slow)
	}()
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: shop\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the answer never started")
	}
	stop()
	select {
	case err := <-finished:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("an answer past the stop bound: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the website never stopped")
	}
	// The server ends the held answer by closing its connection.
	read := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, conn)
		read <- err
	}()
	select {
	case err := <-read:
		t.Logf("the held answer ended (read error: %v)", err)
	case <-time.After(2 * time.Second):
		t.Fatal("an answer outlived the website's stop")
	}
}
