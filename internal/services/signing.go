// Fetch Accounts' signing key: read from the file its settings name, parsed
// and checked once, and kept with its signer until either file changes, so a
// token costs one signature and two file stats, not a key parse.

package services

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
	"github.com/Alex-Zechariah-02/fetch/internal/trusted"
	"github.com/go-jose/go-jose/v4"
)

// stamp tells a file's versions apart: its size and modification time.
type stamp struct {
	size     int64
	modified time.Time
}

func stampOf(path string) (stamp, error) {
	info, err := os.Stat(path) // #nosec G703 -- path is an operator-configured signing key or TLS file
	if err != nil {
		return stamp{}, err
	}
	return stamp{info.Size(), info.ModTime()}, nil
}

// signingKey is a loaded key with its signer and the stamps of its files.
type signingKey struct {
	settings, key stamp
	path          string // the private key file
	signer        jose.Signer
}

// signerCache holds the current signing key; reloads take mu, so two
// changes are never loaded at once.
type signerCache struct {
	held atomic.Pointer[signingKey]
	mu   sync.Mutex
}

// current returns the signing key of the settings file, loading it again
// when the settings or the key file changed since it was loaded.
func (c *signerCache) current(file string) (*signingKey, error) {
	settingsStamp, err := stampOf(file)
	if err != nil {
		return nil, err
	}
	if held := c.held.Load(); held != nil && held.settings == settingsStamp {
		keyStamp, err := stampOf(held.path)
		if err == nil && keyStamp == held.key {
			return held, nil
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	loaded, err := loadSigningKey(file)
	if err != nil {
		return nil, err
	}
	c.held.Store(loaded)
	return loaded, nil
}

// loadSigningKey reads the settings and the key they name, each with the
// stamp of the file it opened: a file replaced during the load keeps the old
// stamp with the old bytes, so the next token sees the new stamp and loads again.
func loadSigningKey(file string) (*signingKey, error) {
	settings := signingSettings{}
	data, settingsStamp, err := readStamped(file, trusted.Trusted)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) || guard.LoneSurrogate(data) || !strictObject(data) {
		return nil, errors.New("invalid signing settings")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&settings) != nil || !validKid(settings.Kid) || !filepath.IsAbs(settings.PrivateKeyFile) {
		return nil, errors.New("signing settings require a key ID and absolute private key file")
	}
	data, keyStamp, err := readStamped(settings.PrivateKeyFile, trusted.Private)
	if err != nil {
		return nil, err
	}
	block, rest := pem.Decode(data)
	if block == nil || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 || !bytes.HasPrefix(bytes.TrimSpace(data), []byte("-----BEGIN ")) {
		return nil, errors.New("invalid private key PEM")
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		if rsaKey, ok := parsed.(*rsa.PrivateKey); ok {
			key = rsaKey
		}
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("an RSA private key is required")
	}
	if key == nil || key.N.BitLen() < guard.MinRSA || key.N.BitLen() > guard.MaxRSA || key.Validate() != nil {
		return nil, fmt.Errorf("an RSA private key of %d to %d bits is required", guard.MinRSA, guard.MaxRSA)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", settings.Kid))
	if err != nil {
		return nil, err
	}
	return &signingKey{settings: settingsStamp, key: keyStamp, path: settings.PrivateKeyFile, signer: signer}, nil
}
func validKid(kid string) bool {
	// 1 to guard.MaxKid letters, digits, _ - . : safe in a JWT header and accepted by built-in protection.
	if len(kid) < 1 || len(kid) > guard.MaxKid {
		return false
	}
	for _, c := range kid {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}
