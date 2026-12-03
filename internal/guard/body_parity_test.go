// Parity with the gateway's body checks for number bounds and content codings.

package guard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBodyParity(t *testing.T) {
	schema := map[string]any{"type": "object"}
	compiled, err := compileSchema("note", schema)
	if err != nil {
		t.Fatal(err)
	}
	rule := &rule{Operation: Operation{MaxBytes: 1024, Schema: schema}, schema: compiled}

	number := `{"n":` + strings.Repeat("1", 40) + `}`
	r := httptest.NewRequest(http.MethodPost, "/orders/note", strings.NewReader(number))
	r.Header.Set("Content-Type", "application/json")
	refused := readBody(r, []byte(number), rule)
	if refused == nil || refused.reason != "number_not_comparable" {
		t.Fatalf("40-digit number: %+v, want reason number_not_comparable", refused)
	}

	body := `{"x":"ok"}`
	r = httptest.NewRequest(http.MethodPost, "/orders/note", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Content-Encoding", "identity\r")
	if refused := readBody(r, []byte(body), rule); refused != nil {
		t.Fatalf("identity followed by a carriage return: %+v, want accepted", refused)
	}
}
