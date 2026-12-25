// The loopback port offset's tests: fixed address cases plus the values
// shared through the table, run against Fetch's Read and Offset.

package ports

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A missed or doubled offset would bind another process's listener or misroute
// the demonstration to that process's services.
func TestOffsetAddresses(t *testing.T) {
	t.Setenv("EAT_PORT_OFFSET", "1000")
	for address, want := range map[string]string{
		"127.0.0.2:9480": "127.0.0.2:10480", "127.0.0.1:9440": "127.0.0.1:10440",
		"127.0.0.1:9450": "127.0.0.1:10450", "127.0.0.1:9501": "127.0.0.1:10501",
		"127.0.0.1:9505": "127.0.0.1:10505", "127.0.0.1:9605": "127.0.0.1:10605",
		"[::1]:9480": "[::1]:10480",
	} {
		offset, err := Read()
		if err != nil {
			t.Fatal(err)
		}
		got, err := Offset(address, offset)
		if err != nil || got != want {
			t.Errorf("Offset(%q): %q, %v; want %q", address, got, err, want)
		}
	}
	for _, offset := range []string{"-1", "x", "1.5", "65536", " 1000", "1000 "} {
		t.Setenv("EAT_PORT_OFFSET", offset)
		if got, err := Read(); err == nil {
			t.Errorf("invalid offset %q accepted: %d", offset, got)
		}
	}
	if got, err := Offset("127.0.0.1:9605", 65535); err == nil {
		t.Errorf("a port past 65535 accepted: %q", got)
	}
	for _, offset := range []string{"", "0"} {
		t.Setenv("EAT_PORT_OFFSET", offset)
		read, err := Read()
		if err != nil || read != 0 {
			t.Errorf("zero offset %q read as %d, %v", offset, read, err)
		}
		if got, err := Offset("127.0.0.1:9440", read); err != nil || got != "127.0.0.1:9440" {
			t.Errorf("zero offset: %q %v", got, err)
		}
	}
}

// The values this table shares with the gateway and the browser tests must
// behave alike here: Read parses EAT_PORT_OFFSET once, then Offset applies
// it to the loopback port's base.
func TestOffsetCases(t *testing.T) {
	// Serial: EAT_PORT_OFFSET is process-wide environment.
	table := filepath.Join("testdata", "offsets.json")
	source, err := os.Open(table)
	if err != nil {
		t.Fatalf("the shared offset table: %v", err)
	}
	var offsets struct {
		Base     int            `json:"base"`
		Accepted map[string]int `json:"accepted"`
		Refused  []string       `json:"refused"`
	}
	decoder := json.NewDecoder(source)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&offsets); err != nil {
		t.Fatalf("decoding %s: %v", table, err)
	}
	if err := source.Close(); err != nil {
		t.Fatal(err)
	}
	if len(offsets.Accepted) == 0 || len(offsets.Refused) == 0 {
		t.Fatalf("%s holds %d accepted and %d refused offsets; want some of each", table, len(offsets.Accepted), len(offsets.Refused))
	}
	address := fmt.Sprintf("127.0.0.1:%d", offsets.Base)
	for value, number := range offsets.Accepted {
		t.Setenv("EAT_PORT_OFFSET", value)
		offset, err := Read()
		if err != nil {
			t.Errorf("offset %q: %v", value, err)
			continue
		}
		want := fmt.Sprintf("127.0.0.1:%d", offsets.Base+number)
		if got, err := Offset(address, offset); err != nil || got != want {
			t.Errorf("offset %q: %q, %v; want %q", value, got, err, want)
		}
	}
	for _, value := range offsets.Refused {
		t.Setenv("EAT_PORT_OFFSET", value)
		offset, err := Read()
		if err == nil {
			_, err = Offset(address, offset)
		}
		if err == nil {
			t.Errorf("refused offset %q accepted: %d", value, offset)
		}
	}
}
