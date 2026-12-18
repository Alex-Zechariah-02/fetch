// Stand-in servers of the cmd/demo tests report their listener's Accept
// errors and close through the test log, so a stand-in that stops accepting
// connections leaves its cause in the failure output.

package main

import (
	"net"
	"net/http/httptest"
	"testing"
)

// traced is a stand-in server's listener that logs each Accept error and
// each close to t.
type traced struct {
	net.Listener
	t testing.TB
}

func (l traced) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		l.t.Logf("stand-in %s: accept: %v", l.Addr(), err)
	}
	return conn, err
}

func (l traced) Close() error {
	err := l.Listener.Close()
	l.t.Logf("stand-in %s: listener closed (%v)", l.Addr(), err)
	return err
}

// trace makes an unstarted server's listener log to t. httptest's Close waits
// for the serving goroutine, so every log line comes before the test ends.
func trace(t testing.TB, server *httptest.Server) {
	t.Helper()
	server.Listener = traced{Listener: server.Listener, t: t}
}
