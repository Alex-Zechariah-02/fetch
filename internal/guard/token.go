// Bearer token checks: the Accounts public keys by key ID, and the RS256
// token profile the gateway applies (header members, issuer, audience,
// subject, expiry, not-before and roles), with a clock leeway.

package guard

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	josejson "github.com/go-jose/go-jose/v4/json"
)

// The Fetch token profile (contract section 2): every API accepts the tokens
// Accounts issues for the gateway, so one token works in every mode.
const (
	// Issuer is the iss claim Accounts signs and the guard requires.
	Issuer = "fetch-accounts"
	// Audience is the aud claim Accounts signs and the guard requires.
	Audience = "fetch-gateway"
	// MaxSubject is the longest sub claim, in bytes, the guard accepts.
	MaxSubject = 128
)

const (
	// 4096 bytes caps the header memory and parsing cost of one request.
	maxTokenBytes = 4096
	// 64 roles caps the sorting, logging and header building one token causes.
	maxRoles = 64
	maxRole  = 64
	MaxKid   = 64
	// Far-future exp and nbf values are refused, so a token's validity has a ceiling.
	maxNumericDate = 253402300799 // 9999-12-31T23:59:59Z
	// MinRSA is the smallest standard RSA key in bits; MaxRSA caps verify cost.
	MinRSA = 2048
	MaxRSA = 8192
)

// Key is a trusted Accounts signing key: its key ID and public key file.
type Key struct {
	Kid           string `json:"kid"`
	PublicKeyFile string `json:"public_key_file"`
}

// identity is a verified token's subject and asserted roles, sorted and
// without repeats.
type identity struct {
	subject string
	roles   []string
}

// parseKey reads an RSA public key of MinRSA to MaxRSA bits from PEM.
func parseKey(data []byte) (*rsa.PublicKey, error) {
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "PUBLIC KEY" || strings.TrimSpace(string(rest)) != "" {
		return nil, errors.New("a PEM public key is required")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok || key.N.BitLen() < MinRSA || key.N.BitLen() > MaxRSA {
		return nil, fmt.Errorf("an RSA public key of %d to %d bits is required", MinRSA, MaxRSA)
	}
	return key, nil
}

// bearer returns the token of exactly one "Bearer <token>" field, or the
// refusal reason: a repeated field is ambiguous and refused.
func bearer(fields []string) (string, string) {
	if len(fields) == 0 {
		return "", "missing_credential"
	}
	scheme, token, found := strings.Cut(fields[0], " ")
	if len(fields) > 1 || !found || !strings.EqualFold(scheme, "Bearer") || !compact(token) {
		return "", "malformed_credential"
	}
	return token, ""
}

// compact accepts at most maxTokenBytes of three non-empty base64url
// segments, the compact JWS form every reader expects.
func compact(token string) bool {
	if len(token) > maxTokenBytes {
		return false
	}
	header, rest, _ := strings.Cut(token, ".")
	payload, signature, _ := strings.Cut(rest, ".")
	// A fourth segment stays in signature, whose dot fails the alphabet check.
	return encoded(header) && encoded(payload) && encoded(signature)
}

// encoded reports that segment is non-empty base64url without padding.
func encoded(segment string) bool {
	return segment != "" && strings.Trim(segment, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") == ""
}

// verify checks token at now with the key its header names. Nothing in the
// token is trusted before the signature verifies; the header is read first
// only to refuse it.
func verify(keys map[string]*rsa.PublicKey, token string, now time.Time) (identity, string) {
	header, rest, _ := strings.Cut(token, ".")
	body, sealed, found := strings.Cut(rest, ".")
	kid, reason := checkHeader(header)
	if reason != "" {
		return identity{}, reason
	}
	key := keys[kid]
	if key == nil {
		return identity{}, "unknown_kid"
	}
	if !found || strings.Contains(sealed, ".") {
		return identity{}, "malformed_credential"
	}
	payload, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return identity{}, "malformed_credential"
	}
	signature, err := base64.RawURLEncoding.DecodeString(sealed)
	if err != nil {
		return identity{}, "malformed_credential"
	}
	// RS256 is RSASSA-PKCS1-v1_5 with SHA-256 over the encoded header, a dot
	// and the encoded payload (RFC 7515 section 5.2, RFC 7518 section 3.3);
	// checkHeader admitted exactly that algorithm.
	digest := sha256.Sum256([]byte(token[:len(header)+1+len(body)]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil {
		return identity{}, "invalid_signature"
	}
	return checkClaims(payload, now)
}

// checkHeader allows only "alg" (RS256), "kid" (required) and "typ" (JWT);
// members that carry or locate a key, or add processing rules, refuse the
// token. go-jose's decoder refuses repeated member names.
func checkHeader(segment string) (string, string) {
	data, err := base64.RawURLEncoding.DecodeString(segment)
	var header map[string]any
	if err != nil || josejson.Unmarshal(data, &header) != nil || header == nil {
		return "", "malformed_credential"
	}
	kid, hasKid := header["kid"].(string)
	alg, hasAlg := header["alg"].(string)
	if !hasAlg || alg != string(jose.RS256) || !hasKid || kid == "" || len(kid) > MaxKid || !printableASCII(kid) {
		return "", "unsupported_header"
	}
	for name, value := range header {
		typ, isString := value.(string)
		switch {
		case name == "alg" || name == "kid":
		case name == "typ" && isString && strings.EqualFold(typ, "JWT"):
		default:
			return "", "unsupported_header"
		}
	}
	return kid, ""
}

// clockLeeway is the gateway's default gateway.jwt.clock_skew.
const clockLeeway = 60 * time.Second

// checkClaims applies the claim profile to a verified payload: the token is
// valid before "exp" and from "nbf" onwards (RFC 7519), with clockLeeway.
func checkClaims(payload []byte, now time.Time) (identity, string) {
	var claims map[string]any
	if josejson.Unmarshal(payload, &claims) != nil || claims == nil {
		return identity{}, "invalid_claims"
	}
	subject, hasSubject := claims["sub"].(string)
	expires, hasExpiry := numericDate(claims["exp"])
	notBefore, validStart := time.Time{}, true
	if value, present := claims["nbf"]; present {
		notBefore, validStart = numericDate(value)
	}
	claimed, hasIssuer := claims["iss"].(string)
	roles, validRoles := roleClaim(claims)
	switch {
	case !hasSubject || !SubjectID(subject) || !hasExpiry || !validStart || !hasIssuer || !validRoles:
		return identity{}, "invalid_claims"
	case claimed != Issuer:
		return identity{}, "wrong_issuer"
	}
	if reason := checkAudience(claims["aud"]); reason != "" {
		return identity{}, reason
	}
	// The gateway's default leeway for clock difference with the issuer, on
	// both times, so built-in protection and the gateway accept the same tokens.
	if !now.Before(expires.Add(clockLeeway)) {
		return identity{}, "expired"
	}
	if now.Before(notBefore.Add(-clockLeeway)) {
		return identity{}, "not_yet_valid"
	}
	return identity{subject: subject, roles: roles}, ""
}

// roleClaim reads the optional "roles" array: at most maxRoles identifiers.
func roleClaim(claims map[string]any) ([]string, bool) {
	value, present := claims["roles"]
	if !present {
		return []string{}, true
	}
	items, ok := value.([]any)
	if !ok || len(items) > maxRoles {
		return nil, false
	}
	roles := []string{}
	for _, item := range items {
		role, ok := item.(string)
		if !ok || !roleID(role) {
			return nil, false
		}
		roles = append(roles, role)
	}
	slices.Sort(roles)
	return slices.Compact(roles), true
}

// checkAudience accepts a string, or an array of strings, naming audience.
func checkAudience(value any) string {
	switch claimed := value.(type) {
	case string:
		if claimed != Audience {
			return "wrong_audience"
		}
		return ""
	case []any:
		named := false
		for _, item := range claimed {
			name, ok := item.(string)
			if !ok {
				return "invalid_claims"
			}
			named = named || name == Audience
		}
		if !named {
			return "wrong_audience"
		}
		return ""
	}
	return "invalid_claims"
}

// numericDate converts a JSON number of seconds since the epoch, possibly
// fractional, to a time; any other JSON type is refused.
func numericDate(value any) (time.Time, bool) {
	seconds, ok := value.(float64)
	if !ok || seconds < 0 || seconds > maxNumericDate {
		return time.Time{}, false
	}
	whole := math.Floor(seconds)
	return time.Unix(int64(whole), int64(math.Round((seconds-whole)*1e9))), true
}

func printableASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x21 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

// SubjectID reports whether id is 1 to MaxSubject printable ASCII characters
// with no spaces, so a subject is safe to log and to pass on in a header.
func SubjectID(id string) bool {
	if id == "" || len(id) > MaxSubject {
		return false
	}
	return printableASCII(id)
}

// roleID accepts 1 to 64 letters, digits, '.', '_' and '-', starting with a
// letter or digit.
func roleID(id string) bool {
	if id == "" || len(id) > maxRole {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		alphanumeric := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alphanumeric && (i == 0 || c != '.' && c != '_' && c != '-') {
			return false
		}
	}
	return true
}
