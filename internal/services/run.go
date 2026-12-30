// The lifecycle of a Fetch service: its API, control and loopback internal
// listeners, served until the context ends, then shut down together.

package services

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

// InternalHost is where the services call each other in plain HTTP, at
// their APIs' ports.
var InternalHost = netip.AddrFrom4([4]byte{127, 0, 0, 1})

var errTLSLoopback = errors.New("TLS takes another address than 127.0.0.1, where the services call each other")

func isInternal(path string) bool {
	return strings.HasPrefix(path, guard.InternalPrefix)
}

// internal serves only the /internal/ endpoints, each still requiring the
// caller's key; every other path is not found.
func (s *Service) internal() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isInternal(r.URL.Path) {
			w.Header().Set(serviceHeader, s.name)
			writeJSON(w, notFound())
			return
		}
		s.ServeHTTP(w, r)
	})
}

// external serves next except the /internal/ paths, which are not found.
func (s *Service) external(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isInternal(r.URL.Path) {
			w.Header().Set(serviceHeader, s.name)
			writeJSON(w, notFound())
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Bound is a service's listeners, bound before it serves: the API, the
// control endpoints and, for a callee behind TLS, /internal/ alone on
// InternalHost at the API's port. Run serves and closes them.
type Bound struct {
	api, control, internal net.Listener
}

func (b *Bound) API() string { return b.api.Addr().String() }

func (b *Bound) Control() string { return b.control.Addr().String() }

func (b *Bound) Close() error {
	var err error
	for _, l := range []net.Listener{b.api, b.control, b.internal} {
		if l != nil {
			err = errors.Join(err, l.Close())
		}
	}
	return err
}

// Bind opens s's API on listen (see Listen for ingress) and its control
// endpoints on the loopback address control. When the API takes only the
// gateway's certificate, a callee of the other services also listens for
// /internal/ alone on 127.0.0.1 at the API's port, where those calls arrive.
// On an error nothing stays bound.
func Bind(s *Service, listen, control string, ingress Ingress) (*Bound, error) {
	if address, err := netip.ParseAddrPort(control); err != nil || !address.Addr().IsLoopback() {
		return nil, errors.New("the control listener must be a literal loopback address")
	}
	// On InternalHost the services call each other in plain HTTP at the API's
	// port, which a TLS listener there would already hold.
	if address, err := netip.ParseAddrPort(listen); err == nil && address.Addr().Unmap() == InternalHost && ingress != (Ingress{}) {
		return nil, errTLSLoopback
	}
	api, err := Listen(listen, ingress)
	if err != nil {
		return nil, err
	}
	b := &Bound{api: api}
	if b.control, err = Listen(control, Ingress{}); err != nil {
		return nil, errors.Join(err, b.Close())
	}
	if ingress == (Ingress{}) || !called(s.name) {
		return b, nil
	}
	tcpAddr, ok := api.Addr().(*net.TCPAddr)
	if !ok {
		return nil, errors.Join(errors.New("API listener does not expose a TCP address"), b.Close())
	}
	internal := netip.AddrPortFrom(InternalHost, uint16(tcpAddr.Port)).String() // #nosec G115 -- a TCP port fits 16 bits
	if b.internal, err = Listen(internal, Ingress{}); err != nil {
		return nil, errors.Join(err, b.Close())
	}
	return b, nil
}

var errWorkers = fmt.Errorf("the background work did not end within %v", guard.CloseWait)

// close closes s's security log and stops its background work, both within
// guard.CloseWait; later calls do nothing. The work goes on until the last guarded
// request has ended: a request can still leave it a release to retry.
func (s *Service) close() {
	s.closing.Do(func() {
		limit := time.NewTimer(guard.CloseWait)
		defer limit.Stop()
		logged, stopped := make(chan error, 1), make(chan struct{})
		go func() {
			if s.guard == nil {
				logged <- nil
				return
			}
			logged <- s.guard.Close()
		}()
		go func() {
			defer close(stopped)
			if s.guard != nil {
				<-s.guard.Idle()
			}
			if closer, ok := s.data.(interface{ close() }); ok {
				closer.close()
			}
		}()
		s.closeError = <-logged
		select {
		case <-stopped:
			return
		default:
		}
		select {
		case <-stopped:
		case <-limit.C:
			s.closeError = errors.Join(s.closeError, errWorkers)
		}
	})
}

// checkSecret refuses a control secret outside minSecret to maxSecret bytes.
func checkSecret(secret []byte) error {
	if len(secret) < minSecret || len(secret) > maxSecret {
		return fmt.Errorf("control secret must contain %d to %d bytes", minSecret, maxSecret)
	}
	return nil
}

// NewServer returns the services' bounded HTTP server for handler, used by
// every listener of Run and by the demo's own servers, so the limits exist
// once. write must outlast the slowest answer handler gives.
func NewServer(handler http.Handler, write time.Duration) *http.Server {
	// A gateway reuses its connections to the APIs and must close them
	// before the API does; without IdleTimeout, net/http would close idle
	// connections after the 10 s ReadTimeout.
	const idleTimeout = 2 * time.Minute
	// 10 s reads a ticketBody body on a slow link and outlasts the slowest
	// answer, a report that waits at most 4 s for Orders; every list is paged,
	// so no answer is large. 64 KiB of headers holds a token and the
	// gateway's assertion many times over, where Go's default is 1 MiB.
	const maxHeaderBytes = 64 << 10
	return &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: write, IdleTimeout: idleTimeout, MaxHeaderBytes: maxHeaderBytes}
}

// Run serves s on the listeners of b until ctx ends or its security log can never
// open, then shuts them down together. It closes b in every case and reports an
// incomplete stop.
func Run(ctx context.Context, s *Service, b *Bound, secret []byte) (result error) {
	defer func() {
		s.close()
		result = errors.Join(result, s.closeError)
	}()
	if err := checkSecret(secret); err != nil {
		return errors.Join(err, b.Close())
	}
	s.start()
	api := s.api()
	listeners := []net.Listener{b.api, b.control}
	handlers := []http.Handler{api, s.Control(secret)}
	if b.internal != nil {
		// The gateway-facing TLS listener serves no /internal/ path: those
		// calls arrive only on the loopback listener.
		handlers[0] = s.external(api)
		listeners = append(listeners, b.internal)
		handlers = append(handlers, s.internal())
	}
	var servers []*http.Server
	for _, handler := range handlers {
		servers = append(servers, NewServer(handler, 10*time.Second))
	}
	errs := make(chan error, len(servers))
	for i, server := range servers {
		go func() { errs <- server.Serve(listeners[i]) }()
	}
	var refused <-chan struct{}
	if s.guard != nil {
		refused = s.guard.Refused()
	}
	select {
	case <-ctx.Done():
	case <-refused:
		result = s.guard.LogError()
	case result = <-errs:
	}
	// Five seconds for open connections to drain before Close ends them.
	const shutdownTimeout = 5 * time.Second
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	for _, server := range servers {
		if err := server.Shutdown(stop); err != nil {
			result = errors.Join(result, err, server.Close())
		}
	}
	if errors.Is(result, http.ErrServerClosed) {
		return nil
	}
	return result
}
