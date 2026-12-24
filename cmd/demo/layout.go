// The addresses of the demonstration's listeners: their fixed bases, all moved
// by one port offset.

package main

import (
	"net/netip"
	"strconv"

	"github.com/Alex-Zechariah-02/fetch/internal/ports"
	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// layout holds the addresses of one demonstration. The administrator dashboard
// and the data plane are on different loopback hosts because browsers scope
// cookies by host, not port: the administrator's session cookie must never
// accompany a data-plane request forwarded to a business service.
type layout struct {
	admin, data, metrics string // the gateway's listeners
	site                 string // the shop's own upstream, reached only through the gateway's public website operations
	services             []demoService
}

type demoService struct {
	name, listen, control string
}

// resolved is this process's layout, complete before main starts. An invalid
// offset stops the command before it opens deployment state or starts any
// process.
var resolved, portSetupError = processLayout()

func processLayout() (layout, error) {
	offset, err := ports.Read()
	if err != nil {
		return layout{}, err
	}
	return resolve(offset)
}

// resolve is the layout with every base port moved by offset.
func resolve(offset uint16) (layout, error) {
	moved := layout{admin: "127.0.0.1:9440", data: ports.Data, metrics: "127.0.0.1:9450", site: "127.0.0.1:9506"}
	for _, listener := range services.Listeners() {
		moved.services = append(moved.services, demoService{listener.Name, listener.API, listener.Control})
	}
	addresses := []*string{&moved.admin, &moved.data, &moved.metrics, &moved.site}
	for i := range moved.services {
		addresses = append(addresses, &moved.services[i].listen, &moved.services[i].control)
	}
	for _, address := range addresses {
		value, err := ports.Offset(*address, offset)
		if err != nil {
			return layout{}, err
		}
		*address = value
	}
	return moved, nil
}

func dataPort() string {
	return strconv.Itoa(int(netip.MustParseAddrPort(resolved.data).Port()))
}

// gatewayAddresses are the gateway's three listeners, in a new slice each call.
func gatewayAddresses() []string {
	return []string{resolved.admin, resolved.data, resolved.metrics}
}
