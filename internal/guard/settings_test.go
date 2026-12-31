// The trusted keys file: a read error keeps its cause, and a wrong number of
// keys says how many were found.

package guard

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestPublicKeyFileHoldsOneWholeKey(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	whole := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	damaged := slices.Clone(whole)
	damaged[len(damaged)/2] = '!'
	if _, err := parseKey(whole); err != nil {
		t.Errorf("one key: %v", err)
	}
	if _, err := parseKey(slices.Concat(damaged, whole)); err == nil {
		t.Error("a file with a damaged key before the whole one was read")
	}
}

func TestKeysFileRejectsDuplicateKeyIDs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, KeysFile)
	keys := make([]Key, 0, 2)
	for _, name := range []string{"first.pem", "second.pem"} {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0o600); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, Key{Kid: "shared", PublicKeyFile: file})
	}
	for _, duplicate := range []bool{true, false} {
		if !duplicate {
			keys[1].Kid = "second"
		}
		data, err := json.Marshal(keys)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		loaded, err := readKeys(path)
		var duplicateErr duplicateKeyError
		if duplicate && (!errors.As(err, &duplicateErr) || duplicateErr.id != "shared") {
			t.Errorf("duplicate trusted key ID silently chose an authority: loaded=%d, error=%v", len(loaded), err)
		}
		if !duplicate && (err != nil || len(loaded) != 2) {
			t.Errorf("distinct trusted keys: loaded=%d, error=%v", len(loaded), err)
		}
	}
}

func TestKeysFileErrorsKeepTheirCause(t *testing.T) {
	t.Parallel()
	ops := []Operation{{ID: "ping", API: "orders", Method: "GET", Target: "/ping", Count: 1, Window: time.Minute}}
	dir := t.TempDir()
	_, err := New(t.Context(), Config{Dir: dir, API: "orders", Operations: ops})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing keys file: %v, want an error wrapping fs.ErrNotExist", err)
	}
	if err := os.WriteFile(filepath.Join(dir, KeysFile), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = New(t.Context(), Config{Dir: dir, API: "orders", Operations: ops})
	var countErr keyCountError
	if !errors.As(err, &countErr) || countErr.found != 0 {
		t.Fatalf("an empty keys list: %v, want the count found", err)
	}
}

// The keys file's decoder refuses a repeated member, data after the value
// and invalid UTF-8, and decodes a valid file.
func TestKeysFileIsReadStrictly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, KeysFile)
	var listed []Key
	write := func(data []byte) {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write([]byte(`[{"kid":"a","kid":"b"}]`))
	if err := readJSON(path, &listed); err == nil {
		t.Error("readJSON accepted a repeated member")
	}
	write([]byte(`[{"kid":"a"}] false`))
	if err := readJSON(path, &listed); err == nil {
		t.Error("readJSON accepted data after the value")
	}
	write([]byte{'[', '{', '"', 'k', 'i', 'd', '"', ':', '"', 0xff, '"', '}', ']'})
	if err := readJSON(path, &listed); err == nil {
		t.Error("readJSON accepted invalid UTF-8")
	}
	write([]byte(`[{"kid":"a","public_key_file":"a.pem"}]`))
	if err := readJSON(path, &listed); err != nil || len(listed) != 1 || listed[0].Kid != "a" {
		t.Fatalf("a valid file: %v, %d keys", err, len(listed))
	}
}
