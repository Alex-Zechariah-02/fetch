// The log of failed calls between services: a client learns only that the other
// service could not confirm, so the cause is kept here, at a bounded rate.

package services

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// faultPause is how long the same failure of the same call stays out of the
// log: an outage fails every checkout and every retry.
const faultPause = time.Minute

// fault is one kind of failure of one call.
type fault struct{ call, cause string }

type faults struct {
	log    *slog.Logger
	mu     sync.Mutex
	logged map[fault]time.Time
}

// newFaults logs to log the failed calls to callee.
func newFaults(log *slog.Logger, callee string) *faults {
	return &faults{log: log.With("callee", callee), logged: map[fault]time.Time{}}
}

// failed reports whether a call got no answer, a refused key or a server
// error, which no client can cause.
func failed(status int, err error) bool {
	return err != nil || status == http.StatusUnauthorized || status >= http.StatusInternalServerError
}

// causeOf names why a call failed, for a log reader.
func causeOf(status int, err error) string {
	var timeout net.Error
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return "time limit"
	case err != nil:
		return "no answer"
	case status == http.StatusUnauthorized:
		return "refused key"
	case status >= http.StatusInternalServerError:
		return "server error"
	}
	return "wrong answer"
}

// report logs that call failed with status or err, once per faultPause for
// each cause. A call that its own caller ended is no failure of the callee.
func (f *faults) report(call string, status int, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	kind, now := fault{call, causeOf(status, err)}, time.Now()
	f.mu.Lock()
	last, found := f.logged[kind]
	due := !found || now.Sub(last) >= faultPause
	if due {
		f.logged[kind] = now
	}
	f.mu.Unlock()
	if !due {
		return
	}
	// The URL in a client error holds the reservation's key.
	if request, ok := errors.AsType[*url.Error](err); ok {
		err = request.Err
	}
	f.log.Error("service call failed", "call", call, "cause", kind.cause, "status", status, "error", err)
}
