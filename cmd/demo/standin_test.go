// Stand-in servers of the cmd/demo tests report their listener's Accept
// errors and close through the test log, so a stand-in that stops accepting
// connections leaves its cause in the failure output. A connect the host
// refuses logs the host's TCP table rows for the stand-in's port, so a refusal
// by the TCP stack leaves the state it met there.

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// wsaRefused is WSAECONNREFUSED, the error Windows gives a refused connect.
// No Linux errno has its number, so it never matches there.
const wsaRefused = syscall.Errno(10061)

// shownRows bounds the TCP table rows a refusal logs; the counts cover all.
const shownRows = 100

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

// refusal logs to t the host's TCP table rows for the port of the first
// refused connect that err holds, and returns err.
func refusal(t testing.TB, err error) error {
	t.Helper()
	dial := refused(err)
	if dial == nil {
		return err
	}
	_, port, split := net.SplitHostPort(dial.Addr.String())
	if split != nil {
		t.Logf("refused connect to %s: %v", dial.Addr, split)
		return err
	}
	t.Logf("connect to port %s refused; host TCP states:\n%s", port, tcpStates(port))
	return err
}

// refused is the first network operation in err's tree, joined errors
// included, whose connect the host refused, or nil.
func refused(err error) *net.OpError {
	var dial *net.OpError
	if errors.As(err, &dial) && dial.Addr != nil && (errors.Is(dial.Err, syscall.ECONNREFUSED) || errors.Is(dial.Err, wsaRefused)) {
		return dial
	}
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) {
		return nil
	}
	for _, branch := range joined.Unwrap() {
		if found := refused(branch); found != nil {
			return found
		}
	}
	return nil
}

// tcpStates is the host's TCP table rows (netstat on Windows, ss elsewhere)
// with an endpoint on port, after a count of them by state.
func tcpStates(port string) string {
	name, args := "ss", []string{"-tan"}
	if runtime.GOOS == "windows" {
		name, args = "netstat", []string{"-ano", "-p", "TCP"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return fmt.Sprintf("%s: %v", name, err)
	}
	counts := map[string]int{}
	total := 0
	var rows []string
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if !hasPort(fields, port) {
			continue
		}
		counts[tcpState(fields)]++
		total++
		if len(rows) < shownRows {
			rows = append(rows, strings.TrimSpace(line))
		}
	}
	return fmt.Sprintf("%d rows by state %v\n%s", total, counts, strings.Join(rows, "\n"))
}

// hasPort says a TCP table row names an endpoint on port.
func hasPort(fields []string, port string) bool {
	for _, field := range fields {
		if strings.HasSuffix(field, ":"+port) {
			return true
		}
	}
	return false
}

// tcpState is a TCP table row's state: ss puts it first, netstat fourth.
func tcpState(fields []string) string {
	if runtime.GOOS != "windows" {
		return fields[0]
	}
	if len(fields) < 4 {
		return "?"
	}
	return fields[3]
}

// trace makes an unstarted server's listener log to t. httptest's Close waits
// for the serving goroutine, so every log line comes before the test ends.
func trace(t testing.TB, server *httptest.Server) {
	t.Helper()
	server.Listener = traced{Listener: server.Listener, t: t}
}
