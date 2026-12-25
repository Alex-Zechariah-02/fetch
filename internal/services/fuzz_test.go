// Fuzzing of the strict JSON object check, the first reader of every
// request body.

package services

import (
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/policy"
	josejson "github.com/go-jose/go-jose/v4/json"
)

// FuzzStrictObject checks that the token walk never panics and that every
// body it accepts is one object to a second decoder, which refuses repeated
// names, with only contract names, no null and bounded nesting.
func FuzzStrictObject(f *testing.F) {
	nested := func(levels int) string {
		return strings.Repeat(`{"a":`, levels-1) + "{}" + strings.Repeat("}", levels-1)
	}
	for _, seed := range []string{
		`{"a":1,"b":[1,{"c":"x"}]}`, `{}`, `{"a":1,"a":2}`, `{"A":1}`, `{"a":null}`, `[1]`, `{"a":1} {"b":2}`,
		`{"a":[{"b":1,"b":2}]}`, `{"a":1,"\u0061":2}`, nested(policy.MaxJSONDepth), nested(policy.MaxJSONDepth + 1), checkoutBody, "",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if !strictObject(body) {
			return
		}
		var object map[string]any
		if err := josejson.Unmarshal(body, &object); err != nil || object == nil {
			t.Fatalf("accepted a body a second decoder refuses: %v", err)
		}
		checkStrict(t, object, 1)
	})
}

// checkStrict fails for a value at the given level that the service
// contracts do not allow.
func checkStrict(t *testing.T, value any, level int) {
	t.Helper()
	switch value := value.(type) {
	case nil:
		t.Fatal("accepted a null")
	case map[string]any:
		if level > policy.MaxJSONDepth {
			t.Fatalf("accepted an object at level %d", level)
		}
		for name, member := range value {
			if name == "" || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") != "" {
				t.Fatalf("accepted the member name %q", name)
			}
			checkStrict(t, member, level+1)
		}
	case []any:
		if level > policy.MaxJSONDepth {
			t.Fatalf("accepted an array at level %d", level)
		}
		for _, item := range value {
			checkStrict(t, item, level+1)
		}
	}
}
