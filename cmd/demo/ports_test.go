// Every demo address is its base moved by the process's EAT_PORT_OFFSET.

package main

import (
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/ports"
)

func TestDemoAddressesRespectOffset(t *testing.T) {
	named := map[string]demoService{}
	for _, service := range fetchServices {
		named[service.name] = service
	}
	for _, entry := range []struct{ base, got string }{
		{"127.0.0.1:9440", adminListen}, {"127.0.0.2:9480", dataListen},
		{"127.0.0.1:9501", named["inventory"].listen}, {"127.0.0.1:9601", named["inventory"].control},
		{"127.0.0.1:9502", named["orders"].listen}, {"127.0.0.1:9602", named["orders"].control},
		{"127.0.0.1:9503", named["reports"].listen}, {"127.0.0.1:9603", named["reports"].control},
		{"127.0.0.1:9504", named["support"].listen}, {"127.0.0.1:9604", named["support"].control},
		{"127.0.0.1:9505", named["accounts"].listen}, {"127.0.0.1:9605", named["accounts"].control},
		{"127.0.0.1:9450", metricsListen},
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
