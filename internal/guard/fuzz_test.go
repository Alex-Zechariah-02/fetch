// Fuzzing of the token check, the first reader of every caller's credential.

package guard

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

// FuzzVerify checks that verification never panics, refuses every raw token
// (the fuzzer has no key, so an accepted one is a forgery), and accepts a
// header and claims that the trusted key signed only if they keep the token
// profile. The key signs each input here, or no fuzzed claim would be read.
func FuzzVerify(f *testing.F) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		f.Fatal(err)
	}
	keys := map[string]*rsa.PublicKey{"k1": &key.PublicKey}
	now := time.Unix(1_800_000_000, 0)
	encode := base64.RawURLEncoding.EncodeToString
	header := `{"alg":"RS256","kid":"k1","typ":"JWT"}`
	claims := func(rest string) string {
		return fmt.Sprintf(`{"iss":%q,"aud":%q,%s}`, Issuer, Audience, rest)
	}
	valid := claims(`"sub":"cust-001","exp":1800000060,"nbf":1800000000,"roles":["WRITER","CUSTOMER","WRITER"]`)
	unsigned := encode([]byte(header)) + "." + encode([]byte(valid))
	for _, raw := range []string{unsigned, unsigned + ".", unsigned + ".!!", unsigned + ".AAAA.BBBB", "a.b.c", "..", "", encode([]byte(`{"alg":"none"}`)) + ".e30."} {
		f.Add(raw, header, valid)
	}
	for _, seed := range []string{
		"null", `{"alg":"RS256","alg":"RS256","kid":"k1"}`, `{"alg":"ES256","kid":"k1"}`, `{"alg":"RS256","kid":""}`,
		`{"alg":"RS256","kid":"bad kid"}`, `{"alg":"RS256","kid":"k1","jku":"https://example.test"}`, `{"alg":"RS256","kid":"k1","typ":"jwt"}`,
	} {
		f.Add("", seed, valid)
	}
	for _, seed := range []string{
		"null", claims(`"sub":"a","sub":"b","exp":1800000060`), claims(`"sub":"cust-001","exp":"soon"`), claims(`"sub":"cust-001","exp":-1`),
		claims(`"sub":"cust-001","exp":1799999970.9`), claims(`"sub":"cust-001","exp":1799999910`), claims(`"sub":"cust-001","exp":1800000060,"nbf":1800000090`),
		claims(`"sub":"","exp":1800000060`), claims(`"sub":"a b","exp":1800000060`), claims(`"sub":"cust-001","exp":1800000060,"roles":[1]`),
		`{"iss":"other","aud":"fetch-gateway","sub":"cust-001","exp":1800000060}`, `{"iss":"fetch-accounts","aud":["x","fetch-gateway"],"sub":"cust-001","exp":1800000060}`,
		`{"iss":"fetch-accounts","aud":["x"],"sub":"cust-001","exp":1800000060}`,
	} {
		f.Add("", header, seed)
	}
	f.Fuzz(func(t *testing.T, raw, header, claims string) {
		if caller, reason := verify(keys, raw, now); reason == "" {
			t.Fatalf("accepted a token the key did not sign, for %q", caller.subject)
		}
		token := encode([]byte(header)) + "." + encode([]byte(claims))
		digest := sha256.Sum256([]byte(token))
		signature, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		caller, reason := verify(keys, token+"."+encode(signature), now)
		if reason != "" {
			if caller.subject != "" || caller.roles != nil {
				t.Fatalf("refused with %q but returned %+v", reason, caller)
			}
			return
		}
		checkHeaderProfile(t, uniqueMembers(t, header))
		checkClaimProfile(t, uniqueMembers(t, claims), caller, now)
	})
}

// uniqueMembers decodes text as one JSON object member by member and fails
// for a repeated name, which a plain decode would hide.
func uniqueMembers(t *testing.T, text string) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(text))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("accepted %q, not an object: %v", text, err)
	}
	members := map[string]any{}
	for decoder.More() {
		token, err := decoder.Token()
		name, isName := token.(string)
		if err != nil || !isName {
			t.Fatalf("accepted %q, whose member has no name: %v", text, err)
		}
		if _, repeated := members[name]; repeated {
			t.Fatalf("accepted %q, which repeats %q", text, name)
		}
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("accepted %q: %v", text, err)
		}
		members[name] = value
	}
	return members
}

// checkHeaderProfile fails unless an accepted header names the algorithm and
// the key, and nothing besides them but the token type.
func checkHeaderProfile(t *testing.T, header map[string]any) {
	t.Helper()
	if header["alg"] != "RS256" || header["kid"] != "k1" {
		t.Fatalf("accepted the header %v", header)
	}
	for name, value := range header {
		if name == "alg" || name == "kid" {
			continue
		}
		if text, ok := value.(string); name != "typ" || !ok || !strings.EqualFold(text, "JWT") {
			t.Fatalf("accepted the header member %q: %v", name, value)
		}
	}
}

// checkClaimProfile fails unless accepted claims keep the token profile and
// caller is the identity they name.
func checkClaimProfile(t *testing.T, claims map[string]any, caller identity, now time.Time) {
	t.Helper()
	audience, ok := claims["aud"].([]any)
	if !ok {
		audience = []any{claims["aud"]}
	}
	if claims["iss"] != Issuer || !slices.Contains(audience, any(Audience)) {
		t.Fatalf("accepted issuer %v and audience %v", claims["iss"], claims["aud"])
	}
	if claims["sub"] != caller.subject || !policy.IsSubjectID(caller.subject) {
		t.Fatalf("accepted subject %v as %q", claims["sub"], caller.subject)
	}
	at, leeway := float64(now.Unix()), policy.DefaultClockSkew.Seconds()
	if expires, ok := claims["exp"].(float64); !ok || expires+leeway <= at {
		t.Fatalf("accepted expiry %v at %v", claims["exp"], at)
	}
	if value, present := claims["nbf"]; present {
		if start, ok := value.(float64); !ok || start-leeway > at {
			t.Fatalf("accepted not-before %v at %v", value, at)
		}
	}
	roles := []string{}
	if value, present := claims["roles"]; present {
		items, ok := value.([]any)
		if !ok {
			t.Fatalf("accepted roles %v", value)
		}
		for _, item := range items {
			role, ok := item.(string)
			if !ok || !policy.IsID(role) {
				t.Fatalf("accepted the role %v", item)
			}
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	if !slices.Equal(slices.Compact(roles), caller.roles) {
		t.Fatalf("roles %v accepted as %v", claims["roles"], caller.roles)
	}
}
