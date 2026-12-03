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
	"strings"
	"testing"
	"time"
)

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
		if duplicate && (err == nil || !strings.Contains(err.Error(), "duplicate") || !strings.Contains(err.Error(), "shared")) {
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
	_, err := New(Config{Dir: dir, API: "orders", Operations: ops})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing keys file: %v, want an error wrapping fs.ErrNotExist", err)
	}
	if err := os.WriteFile(filepath.Join(dir, KeysFile), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = New(Config{Dir: dir, API: "orders", Operations: ops})
	if err == nil || strings.Contains(err.Error(), "<nil>") || !strings.Contains(err.Error(), "found 0") {
		t.Fatalf("an empty keys list: %v, want the count found", err)
	}
}
