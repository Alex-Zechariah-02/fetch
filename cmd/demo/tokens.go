// Demo tokens: before a load run, sign the measurement accounts in at Fetch
// Accounts on this host and write their tokens to a file the load script
// reads, so sign-in is never timed. It connects from the demo proxy's loopback
// address and names each account's own visitor address, as the demo's proxy
// does, so built-in protection counts every sign-in against its own visitor.

package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// limited (load-1000) is the account a load run sends over its rate; the
// other services.LoadAccounts accounts are its customers.
const limited = 1000

var errTokensUsage = fmt.Errorf("tokens takes -accounts, -certs and -out, and optionally -name and -customers (1 to %d)\n%s", services.LoadAccounts-1, usage)
var errTokenExists = errors.New("already exists: name a new token file")
var errTokensExpired = errors.New("a token expired before the last sign-in: sign in fewer customers")

// signer is one account a load run signs in as.
type signer struct {
	ID       string `json:"id"`
	Merchant string `json:"merchant,omitempty"`
	Token    string `json:"token"`
	email    string
}

// tokenFile is what demo tokens writes: the customers load-0001 to
// load-10000 except load-1000, the merchants with a counted stock, and
// load-1000.
type tokenFile struct {
	Customers []signer  `json:"customers"`
	Merchants []signer  `json:"merchants"`
	Limited   signer    `json:"limited"`
	Expires   time.Time `json:"expires"`
}

// tokens is demo tokens: it signs every measurement account in at the
// Accounts address with the client certificate in certs and writes the
// tokens to out, readable by its owner only.
func tokens(args []string) error {
	set := flag.NewFlagSet("tokens", flag.ContinueOnError)
	address := set.String("accounts", "", "Fetch Accounts on this host, IP:port")
	certs := set.String("certs", "", "the gateway's folder from demo certs (its client certificate and CA)")
	out := set.String("out", "", "the new token file to write (an existing file is never replaced)")
	name := set.String("name", "", "the name or address Fetch's certificate holds (default: the -accounts address)")
	// Accounts signs in one account at a time (about 0.1 s of Argon2id each), and
	// tokens live 15 minutes: a run signs in only the customers it needs.
	customers := set.Int("customers", services.LoadAccounts-1, "how many customers to sign in, the first ones of load-0001 to load-10000 without load-1000")
	if err := set.Parse(args); err != nil {
		return err
	}
	target, err := netip.ParseAddrPort(*address)
	if set.NArg() != 0 || err != nil || *out == "" || *customers < 1 || *customers > services.LoadAccounts-1 {
		return errTokensUsage
	}
	if *name == "" {
		*name = target.Addr().String()
	}
	if _, err := os.Lstat(*out); err == nil {
		return fmt.Errorf("%s %w", *out, errTokenExists)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	client, err := tokenClient(*certs, *name)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	file := measurementSigners(*customers)
	everyone := []*signer{&file.Limited}
	for i := range file.Customers {
		everyone = append(everyone, &file.Customers[i])
	}
	for i := range file.Merchants {
		everyone = append(everyone, &file.Merchants[i])
	}
	if file.Expires, err = signAll(client, "https://"+target.String(), everyone); err != nil {
		return err
	}
	// A run with an expired token would count its refusals as results.
	if !file.Expires.After(time.Now()) {
		return fmt.Errorf("first token expired at %s: %w", file.Expires.UTC().Format(time.RFC3339), errTokensExpired)
	}
	// The file holds bearer tokens: written whole, new, and read by its owner only.
	if err := writeNewFile(*out, indented(file)); err != nil {
		return err
	}
	fmt.Printf("%d tokens in %s, the first expiring %s\n", len(everyone), *out, file.Expires.UTC().Format(time.RFC3339))
	return nil
}

// measurementSigners are the accounts of a token file, without tokens: the
// first customers load accounts other than load-1000, the merchants with a
// counted stock, and load-1000.
func measurementSigners(customers int) tokenFile {
	var file tokenFile
	for n := 1; len(file.Customers) < customers; n++ {
		if n == limited {
			continue
		}
		user := services.LoadUser(n)
		file.Customers = append(file.Customers, signer{ID: user.ID, email: user.Email})
	}
	user := services.LoadUser(limited)
	file.Limited = signer{ID: user.ID, email: user.Email}
	for _, user := range services.Users() {
		if user.Merchant != nil && services.CountsStock(*user.Merchant) {
			file.Merchants = append(file.Merchants, signer{ID: user.ID, Merchant: *user.Merchant, email: user.Email})
		}
	}
	return file
}

type signFailure struct {
	id  string
	err error
}

func (f signFailure) Error() string { return fmt.Sprintf("%s: %v", f.id, f.err) }

func (f signFailure) Unwrap() error { return f.err }

// signLimit is how many sign-ins run at a time: Accounts hashes each password
// with Argon2id, so more only queue there.
const signLimit = 8

// signAll signs every account in with signLimit sign-ins at a time, the n-th
// named as visitor 198.18.0.0 + n (the benchmarking range of RFC 2544), and
// returns the earliest expiry. A refused sign-in fails the whole file and
// stops the sign-ins not yet sent.
func signAll(client *http.Client, origin string, everyone []*signer) (time.Time, error) {
	var (
		mutex    sync.Mutex
		earliest time.Time
		failed   error
		group    sync.WaitGroup
	)
	type job struct {
		account *signer
		visitor netip.Addr
	}
	work := make(chan job)
	for range signLimit {
		group.Go(func() {
			for next := range work {
				mutex.Lock()
				stop := failed != nil
				mutex.Unlock()
				// One refused sign-in already fails the file; the rest are not sent.
				if stop {
					continue
				}
				token, expires, err := loginWithClient(client, origin, next.account.email, next.visitor.String())
				mutex.Lock()
				if err != nil {
					failed = errors.Join(failed, signFailure{id: next.account.ID, err: err})
				}
				next.account.Token = token
				if earliest.IsZero() || expires.Before(earliest) {
					earliest = expires
				}
				mutex.Unlock()
			}
		})
	}
	visitor := netip.AddrFrom4([4]byte{198, 18, 0, 0})
	for _, account := range everyone {
		work <- job{account: account, visitor: visitor}
		visitor = visitor.Next()
	}
	close(work)
	group.Wait()
	return earliest, failed
}

// tokenClient connects from 127.0.0.1 with the gateway's client certificate
// in folder and accepts only a server certificate the folder's CA issued for
// name.
func tokenClient(folder, name string) (*http.Client, error) {
	certificate, err := tls.LoadX509KeyPair(filepath.Join(folder, clientCertFile), filepath.Join(folder, clientKeyFile))
	if err != nil {
		return nil, err
	}
	authority, err := os.ReadFile(filepath.Join(folder, caFile))
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authority) {
		return nil, fmt.Errorf("%s holds no certificate", filepath.Join(folder, caFile))
	}
	config := &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: name}
	// From the demo proxy's address, the only peer whose visitor address built-in protection trusts.
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(localProxyAddress)}, Timeout: 5 * time.Second}
	transport := &http.Transport{Proxy: nil, DialContext: dialer.DialContext, TLSClientConfig: config, MaxIdleConnsPerHost: signLimit}
	// Thirty seconds a sign-in: Argon2id under signLimit parallel sign-ins can take seconds on a small host.
	return &http.Client{Timeout: 30 * time.Second, Transport: transport, CheckRedirect: refuseRedirect}, nil
}
