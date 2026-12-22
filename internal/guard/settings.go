// Reading the settings folder: bounded files from trusted locations, strict
// JSON, and the trusted keys file with each key it names.

package guard

import (
	"bytes"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Alex-Zechariah-02/apiward/policy"
	"github.com/Alex-Zechariah-02/fetch/internal/trusted"
)

// maxKeys bounds the key files read at startup.
const maxKeys = 64

type keyCountError struct{ found int }

func (e keyCountError) Error() string {
	return fmt.Sprintf("%s: one to %d trusted keys are required, found %d", KeysFile, maxKeys, e.found)
}

type duplicateKeyError struct{ id string }

func (e duplicateKeyError) Error() string {
	return fmt.Sprintf("%s: duplicate key ID %q", KeysFile, e.id)
}

func readFile(path string, limit int64) ([]byte, error) {
	return trusted.ReadBounded(path, limit, trusted.Trusted)
}

// readJSON decodes one strict JSON value: no unknown or repeated members.
func readJSON(path string, value any) error {
	data, err := readFile(path, maxFile)
	if err != nil {
		return err
	}
	if _, reason := policy.DecodeJSON(data); reason != "" {
		return errors.New(reason)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value)
}

// keyIDError is a keys file entry, counted from 1, whose kid is not a key ID.
// It leaves the value out: a credential pasted there must not reach the output.
type keyIDError struct{ entry int }

func (e keyIDError) Error() string {
	return fmt.Sprintf("%s: the kid of entry %d is not a key ID", KeysFile, e.entry)
}

// readKeys reads the keys file at path and each public key it names: one key
// at least, so tokens can verify.
func readKeys(path string) (map[string]*rsa.PublicKey, error) {
	var listed []Key
	if err := readJSON(path, &listed); err != nil {
		return nil, fmt.Errorf("%s: %w", KeysFile, err)
	}
	if len(listed) == 0 || len(listed) > maxKeys {
		return nil, keyCountError{found: len(listed)}
	}
	keys := map[string]*rsa.PublicKey{}
	for i, key := range listed {
		if !policy.IsID(key.Kid) {
			return nil, keyIDError{entry: i + 1}
		}
		if _, exists := keys[key.Kid]; exists {
			return nil, duplicateKeyError{id: key.Kid}
		}
		data, err := readFile(key.PublicKeyFile, maxFile)
		if err != nil {
			return nil, err
		}
		if keys[key.Kid], err = parseKey(data); err != nil {
			return nil, fmt.Errorf("key %s: %w", key.Kid, err)
		}
	}
	return keys, nil
}
