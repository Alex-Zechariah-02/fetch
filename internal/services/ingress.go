// The listener of a Fetch API, Accounts or the shop: plain HTTP on a loopback
// address, or TLS that admits only clients holding a certificate issued by one
// CA (the gateway's), which any other address requires.

package services

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/trusted"
)

// Ingress names an API listener's TLS files: its certificate chain, its key
// and the CA that issued the only client certificates it admits. All empty
// means plain HTTP, which only a loopback address may serve.
type Ingress struct {
	Certificate, Key, ClientCA string
}

// Listen opens address, one interface's literal IP address and port, for an
// API. Without TLS files only a loopback address is accepted. With all three,
// every connection must complete a TLS 1.2 or later handshake that presents a
// client certificate issued by ClientCA; nothing relaxes that requirement.
func Listen(address string, ingress Ingress) (net.Listener, error) {
	parsed, err := netip.ParseAddrPort(address)
	if err != nil || parsed.Addr().Unmap().IsUnspecified() {
		return nil, fmt.Errorf("%q: an API listens on one interface's literal IP address and a port", address)
	}
	given := 0
	for _, file := range []string{ingress.Certificate, ingress.Key, ingress.ClientCA} {
		if file != "" {
			given++
		}
	}
	switch {
	case given == 0 && parsed.Addr().IsLoopback():
		return net.Listen("tcp", address)
	case given == 0:
		return nil, fmt.Errorf("%s is not a loopback address: set -tls-cert, -tls-key and -client-ca so only the gateway can connect", address)
	case given < 3:
		return nil, errors.New("-tls-cert, -tls-key and -client-ca are set together")
	}
	config, err := ingress.config()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	return tls.NewListener(listener, config), nil
}

type ingressState struct {
	cfg     *tls.Config
	files   ingressFiles // what cfg was made of
	checked int64        // ns since start of the last read
}

// ingressFiles are the bytes of an Ingress's files. A copy can keep the size and the
// time of a file, so only other bytes show a replacement.
type ingressFiles struct {
	cert, key, ca []byte
}

func (f ingressFiles) equal(other ingressFiles) bool {
	return bytes.Equal(f.cert, other.cert) && bytes.Equal(f.key, other.key) && bytes.Equal(f.ca, other.ca)
}

type ingressReloader struct {
	ingress Ingress
	start   time.Time
	held    atomic.Pointer[ingressState]
	mu      sync.Mutex
}

// config is the server TLS configuration of a complete Ingress. The gateway
// speaks HTTP/1.1 to its upstreams, so no other protocol is offered.
func (i Ingress) config() (*tls.Config, error) {
	files, err := i.read()
	if err != nil {
		return nil, err
	}
	cfg, err := files.config()
	if err != nil {
		return nil, err
	}
	r := &ingressReloader{ingress: i, start: time.Now()}
	r.held.Store(&ingressState{cfg: cfg, files: files, checked: int64(time.Since(r.start))})
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		NextProtos:         []string{"http/1.1"},
		GetConfigForClient: r.configForClient,
	}, nil
}

func (r *ingressReloader) configForClient(*tls.ClientHelloInfo) (*tls.Config, error) {
	held := r.held.Load()
	elapsed := int64(time.Since(r.start))
	if elapsed-held.checked < int64(time.Second) {
		return held.cfg, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	held = r.held.Load()
	if elapsed-held.checked < int64(time.Second) {
		return held.cfg, nil
	}
	next := &ingressState{cfg: held.cfg, files: held.files, checked: elapsed}
	files, err := r.ingress.read()
	if err == nil && !files.equal(held.files) {
		var cfg *tls.Config
		if cfg, err = files.config(); err == nil {
			next.cfg, next.files = cfg, files
		}
	}
	if err != nil {
		slog.Error("reloading API TLS files", "error", err)
		r.held.Store(next)
		return held.cfg, nil
	}
	r.held.Store(next)
	return next.cfg, nil
}

// read reads the files. The key must be the service user's alone, and the certificate
// and CA not rewritable by another account, which could let it impersonate the API or
// admit its own clients.
func (i Ingress) read() (ingressFiles, error) {
	cert, certErr := readBoundedFile(i.Certificate, trusted.Trusted)
	key, keyErr := readBoundedFile(i.Key, trusted.Private)
	ca, caErr := readBoundedFile(i.ClientCA, trusted.Trusted)
	if caErr != nil {
		caErr = fmt.Errorf("the client CA: %w", caErr)
	}
	return ingressFiles{cert: cert, key: key, ca: ca}, errors.Join(keyErr, certErr, caErr)
}

// authorities reads the certificates of a client CA file. The reader of crypto/x509
// skips what it cannot read, so the clients of a damaged authority would be refused
// without a word.
func authorities(file []byte) (*x509.CertPool, error) {
	pool, count := x509.NewCertPool(), 0
	block, rest := pem.Decode(file)
	for ; block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" || len(block.Headers) > 0 {
			return nil, errors.New("it holds a block that is no plain certificate")
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		pool.AddCert(certificate)
		count++
	}
	switch {
	case len(bytes.TrimSpace(rest)) > 0 || !trusted.Blocks(file, count):
		return nil, errors.New("it holds data that is no certificate")
	case count == 0:
		return nil, errors.New("it holds no certificate")
	}
	return pool, nil
}

// whole reports whether every PEM block of file can be read.
func whole(file []byte) bool {
	count := 0
	for block, rest := pem.Decode(file); block != nil; block, rest = pem.Decode(rest) {
		count++
	}
	return trusted.Blocks(file, count)
}

// config is the TLS configuration of one connection. It admits only clients with a
// certificate of the client CA.
func (f ingressFiles) config() (*tls.Config, error) {
	if !whole(f.cert) || !whole(f.key) {
		return nil, errors.New("the API certificate or its key holds a block that cannot be read")
	}
	certificate, err := tls.X509KeyPair(f.cert, f.key)
	if err != nil {
		return nil, fmt.Errorf("the API certificate: %w", err)
	}
	clients, err := authorities(f.ca)
	if err != nil {
		return nil, fmt.Errorf("the client CA file: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{certificate},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clients,
		NextProtos:   []string{"http/1.1"},
	}, nil
}
