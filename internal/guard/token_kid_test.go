// Key IDs come from the untrusted token header: non-printable bytes are
// refused before key lookup.

package guard

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

func TestVerifyRefusesNonPrintableKid(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cases := []struct {
		name string
		kid  string
	}{
		{"space", "bad kid"},
		{"delete", "bad\x7fkid"},
	}
	keys := map[string]*rsa.PublicKey{}
	for _, tc := range cases {
		keys[tc.kid] = &key.PublicKey
	}
	sign := func(kid string) string {
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kid))
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(map[string]any{"iss": Issuer, "aud": Audience, "sub": "cust-001", "exp": now.Add(time.Minute).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		signed, err := signer.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		token, err := signed.CompactSerialize()
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	for _, tc := range cases {
		if _, reason := verify(keys, sign(tc.kid), now); reason != "unsupported_header" {
			t.Errorf("%s: reason %q, want unsupported_header", tc.name, reason)
		}
	}
}
