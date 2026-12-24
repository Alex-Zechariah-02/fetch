// Every demo address is its base moved by the process's EAT_PORT_OFFSET, and
// a policy names the addresses of the layout it is given.

package main

import (
	"net/netip"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/ports"
)

func TestDemoAddressesRespectOffset(t *testing.T) {
	named := map[string]demoService{}
	for _, service := range resolved.services {
		named[service.name] = service
	}
	for _, entry := range []struct{ base, got string }{
		{"127.0.0.1:9440", resolved.admin}, {"127.0.0.2:9480", resolved.data},
		{"127.0.0.1:9501", named["inventory"].listen}, {"127.0.0.1:9601", named["inventory"].control},
		{"127.0.0.1:9502", named["orders"].listen}, {"127.0.0.1:9602", named["orders"].control},
		{"127.0.0.1:9503", named["reports"].listen}, {"127.0.0.1:9603", named["reports"].control},
		{"127.0.0.1:9504", named["support"].listen}, {"127.0.0.1:9604", named["support"].control},
		{"127.0.0.1:9505", named["accounts"].listen}, {"127.0.0.1:9605", named["accounts"].control},
		{"127.0.0.1:9450", resolved.metrics},
	} {
		offset, err := ports.Read()
		if err != nil {
			t.Fatal(err)
		}
		want, err := ports.Offset(entry.base, offset)
		if err != nil || entry.got != want {
			t.Errorf("demo address %s: %s, want %s (%v)", entry.base, entry.got, want, err)
		}
	}
}

func TestBaselineNamesTheListenersItIsGiven(t *testing.T) {
	t.Parallel()
	listeners, err := resolve(700)
	if err != nil {
		t.Fatal(err)
	}
	ports := []string{"10201", "10202", "10203", "10204", "10205", "10206"}
	local := decode(t, baselinePolicy(listeners)).Upstreams
	remote := mapSlice(deployedBaseline(listeners, netip.MustParseAddr("192.0.2.10")), "upstreams")
	if len(local) != len(ports) || len(remote) != len(ports) {
		t.Fatalf("%d and %d upstreams, want %d", len(local), len(remote), len(ports))
	}
	for i, port := range ports {
		if want := "127.0.0.1:" + port; local[i].Dial != want {
			t.Errorf("upstream %s dials %s, want %s", local[i].ID, local[i].Dial, want)
		}
		if want := "https://192.0.2.10:" + port; remote[i]["url"] != want {
			t.Errorf("the gateway host's upstream %s is %v, want %s", local[i].ID, remote[i]["url"], want)
		}
	}
	if moved, err := resolve(60000); err == nil {
		t.Errorf("an offset past the last port gave %+v", moved)
	}
}
