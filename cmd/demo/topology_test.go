// fetch/e2e/topology.json and fetch/load/stack.json are copies of the
// demo's addresses, file names, password and measurement accounts, made
// for readers outside Go: the browser tests and the load script. These
// tests pin each copy to the command's own tables, so a copy that parts
// from the source fails here.

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/ports"
	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// topology is fetch/e2e/topology.json: the demo's addresses, file names,
// password and services, each address before EAT_PORT_OFFSET.
type topology struct {
	Admin    string `json:"admin"`
	Data     string `json:"data"`
	Metrics  string `json:"metrics"`
	Site     string `json:"site"`
	Database string `json:"database"`
	Audit    string `json:"audit"`
	Password string `json:"password"`
	Services []struct {
		Name    string `json:"name"`
		API     string `json:"api"`
		Control string `json:"control"`
	} `json:"services"`
}

// stack is fetch/load/stack.json: the service ports and the customer
// naming the load script reads for its direct and local modes.
type stack struct {
	Ports    map[string]int `json:"ports"`
	Customer struct {
		Prefix  string `json:"prefix"`
		Digits  int    `json:"digits"`
		Limited int    `json:"limited"`
	} `json:"customer"`
	Merchants map[string]string `json:"merchants"`
}

// readTable decodes the JSON copy at path into into; a field the type
// does not name fails, so a renamed or added field of a copy is noticed.
// The decoded value encoded again must give the same generic JSON value
// the file holds: a member's name in another letter case decodes but reads
// undefined to a JavaScript reader.
func readTable(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", path))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	encoded, err := json.Marshal(into)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	var held, again any
	if err := json.Unmarshal(data, &held); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if err := json.Unmarshal(encoded, &again); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if !reflect.DeepEqual(held, again) {
		t.Errorf("%s: the copy holds %v, the decoded value encodes %v", path, held, again)
	}
}

func TestTopologyMatchesTheDemo(t *testing.T) {
	t.Parallel()
	var table topology
	readTable(t, filepath.Join("e2e", "topology.json"), &table)
	offset, err := ports.Read()
	if err != nil {
		t.Fatal(err)
	}
	moved := func(base string) string {
		address, err := ports.Offset(base, offset)
		if err != nil {
			t.Fatalf("%s: %v", base, err)
		}
		return address
	}
	for _, entry := range []struct{ name, base, got string }{
		{"admin", table.Admin, resolved.admin},
		{"data", table.Data, resolved.data},
		{"metrics", table.Metrics, resolved.metrics},
		{"site", table.Site, resolved.site},
	} {
		if want := moved(entry.base); entry.got != want {
			t.Errorf("%s: the copy's %s moves to %s, the demo listens on %s", entry.name, entry.base, want, entry.got)
		}
	}
	for _, entry := range []struct{ name, got, want string }{
		{"database", table.Database, databaseFile},
		{"audit", table.Audit, auditFile},
		{"password", table.Password, services.DemoPassword},
	} {
		if entry.got != entry.want {
			t.Errorf("%s: the copy holds %q, the demo's is %q", entry.name, entry.got, entry.want)
		}
	}
	if len(table.Services) != len(resolved.services) {
		t.Fatalf("the copy lists %d services, the demo runs %d", len(table.Services), len(resolved.services))
	}
	for i, service := range resolved.services {
		copied := table.Services[i]
		api := moved(copied.API)
		control := moved(copied.Control)
		if copied.Name != service.name || api != service.listen || control != service.control {
			t.Errorf("service %d: the copy holds %+v, the demo runs %+v", i, copied, service)
		}
	}
}

func TestLoadStackMatchesTheTokenFile(t *testing.T) {
	t.Parallel()
	var table stack
	readTable(t, filepath.Join("load", "stack.json"), &table)
	expected := measurementSigners(limited)
	// run.js numbers the customers from 1 under prefix and digits, skipping limited.
	for i, account := range expected.Customers {
		n := i + 1
		if n >= table.Customer.Limited {
			n++
		}
		if got := fmt.Sprintf("%s%0*d", table.Customer.Prefix, table.Customer.Digits, n); account.ID != got {
			t.Errorf("customer %d: the load script calls %s, the token file signs %s", i, got, account.ID)
		}
	}
	if got := fmt.Sprintf("%s%0*d", table.Customer.Prefix, table.Customer.Digits, table.Customer.Limited); expected.Limited.ID != got {
		t.Errorf("limited: the load script calls %s, the token file signs %s", got, expected.Limited.ID)
	}
	merchants := map[string]string{}
	for _, account := range expected.Merchants {
		merchants[account.Merchant] = account.ID
	}
	if !maps.Equal(table.Merchants, merchants) {
		t.Errorf("merchants: the load script reads %v, the token file signs %v", table.Merchants, merchants)
	}
	// A mix sends to these two services only; without its port a request goes nowhere.
	for _, name := range []string{"inventory", "orders"} {
		if table.Ports[name] == 0 {
			t.Errorf("ports: the load script has no port of %s", name)
		}
	}
	for name, port := range table.Ports {
		listener, found := services.ListenerOf(name)
		if !found {
			t.Errorf("ports: %s is no Fetch service", name)
			continue
		}
		address, err := netip.ParseAddrPort(listener.API)
		if err != nil {
			t.Fatal(err)
		}
		if int(address.Port()) != port {
			t.Errorf("ports: the load script dials %d for %s, the service listens on %s", port, name, listener.API)
		}
	}
}
