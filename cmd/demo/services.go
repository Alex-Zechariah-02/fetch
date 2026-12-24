// Starting the four Fetch APIs and Accounts as children of the demo: their
// arguments for each mode and host, and this run's internal call keys.

package main

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// fetchHost is how the Fetch host of a two-host setup serves the APIs,
// Accounts and the shop: on the address bind, over TLS that admits only the
// gateway's client certificate, the four APIs answering only requests that
// carry the assertion the gateway signed for them.
type fetchHost struct {
	bind    netip.Addr
	ingress services.Ingress
	measure bool // the services and Accounts run in measurement mode
}

func serviceListen(name string) (string, error) {
	for _, service := range resolved.services {
		if service.name == name {
			return service.listen, nil
		}
	}
	return "", fmt.Errorf("unknown service %q", name)
}

var errAccess = errors.New("the checks of the APIs and the gateway key set do not match")

// startServices starts the four Fetch APIs and Accounts with the control
// secret and signing settings in dir and new internal call keys written there, on this machine's loopback addresses or, with host,
// on the Fetch host's address, and returns every address they listen on. The
// calls between services stay on loopback either way. access decides whether
// each checks the gateway's assertion, nothing, or every request itself.
func (c *children) startServices(dir, serviceBinary, accountsBinary string, host *fetchHost, access apiAccess) ([]string, error) {
	requires := access.checks.requiresAssertion()
	if (requires && access.keySet == "") || (!requires && access.keySet != "") {
		return nil, errAccess
	}
	secret := filepath.Join(dir, secretFile)
	if err := newKeys(dir); err != nil {
		return nil, fmt.Errorf("writing the internal call keys: %w", err)
	}
	var addresses []string
	for _, f := range resolved.services {
		binary := serviceBinary
		listen := f.listen
		args := []string{"-control", f.control, "-control-secret", secret}
		if host != nil {
			listen = deployedAddress(f.listen, host.bind)
			args = append(args, "-tls-cert", host.ingress.Certificate, "-tls-key", host.ingress.Key, "-client-ca", host.ingress.ClientCA)
		}
		args = append(args, "-listen", listen)
		if access.checks == builtinChecks {
			args = append(args, "-local-security", filepath.Join(dir, f.name), "-local-security-trusted-proxy", localProxyAddress)
		}
		// Accounts takes the account for refresh and me from the gateway,
		// so it requires the assertion there too; signing in stays open.
		if access.checks == gatewayChecks {
			args = append(args, "-gateway-key", access.keySet)
		}
		if host != nil && host.measure {
			args = append(args, "-measure")
		}
		if f.name == "accounts" {
			binary = accountsBinary
			args = append(args, "-signing-settings", filepath.Join(dir, signingFile))
		} else {
			args = append(args, "-service", f.name, "-keys", dir)
		}
		// The flag for the address of the service that f calls has that
		// service's name.
		if callee, calls := services.Callee(f.name); calls {
			address, err := serviceListen(callee)
			if err != nil {
				return nil, err
			}
			args = append(args, "-"+callee, "http://"+address)
		}
		if _, err := c.start(f.name, binary, args...); err != nil {
			return nil, err
		}
		addresses = append(addresses, listen, f.control)
	}
	return addresses, nil
}

func keyFiles() []string {
	var names []string
	for _, name := range services.Callers() {
		names = append(names, services.KeyFile(name))
	}
	return names
}

// newKeys writes a new internal call key for each calling service into dir,
// as <service>.key readable by its owner only, for this run alone: an old
// file is removed first, so a link left in its place is never written through.
func newKeys(dir string) error {
	for _, name := range keyFiles() {
		path := filepath.Join(dir, name)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = file.Write(newSecret())
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return nil
}
