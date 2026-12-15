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
	keySet  string // the gateway's public key file from demo certs
	measure bool   // the services and Accounts run in measurement mode
}

func serviceListen(name string) (string, error) {
	for _, service := range fetchServices {
		if service.name == name {
			return service.listen, nil
		}
	}
	return "", fmt.Errorf("unknown service %q", name)
}

// startServices starts the four Fetch APIs and Accounts with the control
// secret and signing settings in dir and new internal call keys written there, on this machine's loopback addresses or, with host,
// on the Fetch host's address, and returns every address they listen on. The
// calls between services stay on loopback either way. With protect, each
// checks requests itself with the settings in its subdirectory (built-in protection).
func (c *children) startServices(dir, serviceBinary, accountsBinary string, host *fetchHost, protect bool) ([]string, error) {
	inventory, err := serviceListen("inventory")
	if err != nil {
		return nil, err
	}
	orders, err := serviceListen("orders")
	if err != nil {
		return nil, err
	}
	secret := filepath.Join(dir, secretFile)
	if err := newKeys(dir); err != nil {
		return nil, fmt.Errorf("writing the internal call keys: %w", err)
	}
	if host != nil {
		c.keySet = host.keySet
	}
	var addresses []string
	for _, f := range fetchServices {
		binary := serviceBinary
		listen := f.listen
		args := []string{"-control", f.control, "-control-secret", secret}
		if host != nil {
			listen = deployedAddress(f.listen, host.bind)
			args = append(args, "-tls-cert", host.ingress.Certificate, "-tls-key", host.ingress.Key, "-client-ca", host.ingress.ClientCA)
		}
		args = append(args, "-listen", listen)
		if protect {
			args = append(args, "-local-security", filepath.Join(dir, f.name), "-local-security-trusted-proxy", localProxyAddress)
		}
		// Accounts takes the account for refresh and me from the gateway,
		// so it requires the assertion there too; signing in stays open.
		if c.keySet != "" {
			args = append(args, "-gateway-key", c.keySet)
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
		switch f.name {
		case "orders":
			args = append(args, "-inventory", "http://"+inventory)
		case "reports", "support":
			// Reports reads order history and Support checks a ticket's order at Orders.
			args = append(args, "-orders", "http://"+orders)
		}
		if _, err := c.start(f.name, binary, args...); err != nil {
			return nil, err
		}
		addresses = append(addresses, listen, f.control)
	}
	return addresses, nil
}

// keyFiles name the internal call key file of each calling service.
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
