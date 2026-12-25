// The client of the calls between services (Orders to Inventory, Reports
// and Support to Orders): a loopback HTTP origin, the calling service's key
// on every call, bounded time and answer size, and no redirects.

package services

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	idleCalls        = 256
	internalTimeout  = 2 * time.Second
	maxInternalReply = 1 << 20
)

type serviceClient struct {
	base  string
	key   string
	owner string
	http  *http.Client
}

func newServiceClient(base string, key []byte) (*serviceClient, error) {
	parsed, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	address, err := netip.ParseAddrPort(parsed.Host)
	// Each call appends its path to base, so base must end at the port: even an
	// empty query or fragment delimiter would turn that path into its query or
	// fragment and send the call to "/".
	if err != nil || parsed.Scheme != "http" || !address.Addr().IsLoopback() || address.Port() == 0 ||
		parsed.User != nil || parsed.Path != "" || strings.ContainsAny(base, "?#") {
		return nil, errors.New("internal service destination must be an HTTP literal loopback origin")
	}
	// Go keeps 2 idle connections per host by default, so under load most
	// calls would open a new one; 256 keeps them for the concurrent calls of a
	// busy service, all to one loopback origin.
	transport := &http.Transport{Proxy: nil, ResponseHeaderTimeout: internalTimeout, MaxIdleConns: idleCalls, MaxIdleConnsPerHost: idleCalls}
	return &serviceClient{base: base, key: string(key), http: &http.Client{Timeout: internalTimeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *serviceClient) call(ctx context.Context, method, path string, body []byte, key string) (status int, data []byte, result error) {
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body)) // #nosec G704 -- c.base is a validated loopback origin (newServiceClient)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set(keyHeader, c.key)
	if c.owner != "" {
		request.Header.Set(ownerHeader, c.owner)
	}
	// Work that no request caused, such as a release tried again, names none.
	if cause, found := ctx.Value(causeKey{}).(string); found {
		request.Header.Set(requestHeader, cause)
	}
	if len(body) > 0 {
		request.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := c.http.Do(request) // #nosec G704 -- c.base is a validated loopback origin (newServiceClient)
	if err != nil {
		return 0, nil, err
	}
	defer func() { result = errors.Join(result, response.Body.Close()) }()
	data, err = io.ReadAll(io.LimitReader(response.Body, maxInternalReply+1))
	if err != nil {
		return 0, nil, err
	}
	if len(data) > maxInternalReply {
		return 0, nil, errors.New("internal response exceeds its bound")
	}
	return response.StatusCode, data, nil
}
func (c *serviceClient) close() { c.http.CloseIdleConnections() }
