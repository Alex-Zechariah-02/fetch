// Loopback port offset helper shared across Fetch demo and service commands.

package ports

import (
	"errors"
	"net/netip"
	"os"
	"strconv"
)

// Data is the gateway's data address before EAT_PORT_OFFSET, where the demo
// listens and the measurement sends its requests.
const Data = "127.0.0.2:9480"

const maxPort = 65535

// Read parses the process's EAT_PORT_OFFSET, once per command. Empty means
// zero; a malformed or negative value, or one past 65535, is an error.
func Read() (uint16, error) {
	value := os.Getenv("EAT_PORT_OFFSET")
	if value == "" {
		return 0, nil
	}
	offset, err := strconv.ParseUint(value, 10, 16)
	if err != nil {
		return 0, errors.New("EAT_PORT_OFFSET must be a nonnegative decimal integer")
	}
	return uint16(offset), nil
}

// Offset adds offset to the port of a base address; a port past 65535 is
// an error.
func Offset(address string, offset uint16) (string, error) {
	base, err := netip.ParseAddrPort(address)
	// A literal loopback address with a port only, so the offset never moves a wildcard or host.
	if err != nil || base.Port() == 0 || !base.Addr().IsLoopback() {
		return "", errors.New("demo address must be a literal loopback address with a nonzero port")
	}
	port := uint64(base.Port()) + uint64(offset)
	if port > maxPort {
		return "", errors.New("the port offset exceeds the available port range")
	}
	return netip.AddrPortFrom(base.Addr(), uint16(port)).String(), nil
}
