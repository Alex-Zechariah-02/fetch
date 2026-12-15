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
	info, err := statOf(path)
	if err != nil {
		return stamp{}, err
	}
	return stampFrom(info), nil
}

func statOf(path string) (os.FileInfo, error) {
	info, err := os.Stat(path) // #nosec G703 -- path is an operator-configured signing key or TLS file
	return info, err
}

func stampFrom(info os.FileInfo) stamp {
	return stamp{info.Size(), info.ModTime()}
}

// signingKey is a loaded key with its signer and the stamps and identities
// of its files: a replacement that keeps a file's stamp is still another file.
type signingKey struct {
	settings, key         stamp
	settingsFile, keyFile os.FileInfo
	path                  string // the private key file
	signer                jose.Signer
}

// unchanged reports whether path still names the file loaded with this stamp.
func unchanged(path string, loaded stamp, file os.FileInfo) bool {
	info, err := statOf(path)
	if err != nil {
		return false
	}
	return stampFrom(info) == loaded && os.SameFile(info, file)
}

// signerCache holds the current signing key; reloads take mu, so two
// changes are never loaded at once.
type signerCache struct {
	held atomic.Pointer[signingKey]
	mu   sync.Mutex
}

// current returns the signing key of the settings file, loading it again
// when the settings or the key file changed or was replaced since it was loaded.
func (c *signerCache) current(file string) (*signingKey, error) {
	if held := c.held.Load(); held != nil && unchanged(file, held.settings, held.settingsFile) && unchanged(held.path, held.key, held.keyFile) {
		return held, nil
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
// stamp and identity of the file it opened: a file replaced during the load
// keeps the old file with the old bytes, so the next token loads again.
func loadSigningKey(file string) (*signingKey, error) {
	settings := signingSettings{}
	data, settingsFile, err := trusted.ReadInfo(file, maxOperatorFile, trusted.Trusted)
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
	data, keyFile, err := trusted.ReadInfo(settings.PrivateKeyFile, maxOperatorFile, trusted.Private)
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
	return &signingKey{settings: stampFrom(settingsFile), key: stampFrom(keyFile), settingsFile: settingsFile, keyFile: keyFile, path: settings.PrivateKeyFile, signer: signer}, nil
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
