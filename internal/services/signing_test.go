// The signing key cache never keeps a key under the stamp of a later file:
// once replacements stop, the next token is signed with the key on disk.

package services

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestSigningCacheFollowsReplacedKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	private := filepath.Join(dir, "private.pem")
	settings := filepath.Join(dir, "accounts.json")
	keys := make([]*rsa.PrivateKey, 2)
	blobs := make([][]byte, 2)
	for i := range keys {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		keys[i] = key
		// Different encodings give the two files different sizes, so their stamps differ.
		if i == 0 {
			der, err := x509.MarshalPKCS8PrivateKey(key)
			if err != nil {
				t.Fatal(err)
			}
			blobs[i] = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
		} else {
			blobs[i] = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
		}
	}
	install := func(i int) bool {
		next := private + ".next"
		return os.WriteFile(next, blobs[i], 0o600) == nil && os.Rename(next, private) == nil
	}
	if !install(0) {
		t.Fatal("first key not written")
	}
	document, err := json.Marshal(map[string]string{"kid": "fetch-test-a", "private_key_file": private})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, document, 0o600); err != nil {
		t.Fatal(err)
	}
	current := 0
	for trial := range 300 {
		var cache signerCache
		var wg sync.WaitGroup
		var cause error
		wg.Go(func() { _, cause = cache.current(settings) })
		// A key parse takes milliseconds, so some replacements land between read and stamp.
		time.Sleep(time.Duration(mrand.Int64N(int64(3 * time.Millisecond))))
		if install(1 - current) {
			current = 1 - current
		}
		wg.Wait()
		if cause != nil {
			t.Fatal(cause)
		}
		held, err := cache.current(settings)
		if err != nil {
			t.Fatal(err)
		}
		signed, err := held.signer.Sign([]byte("probe"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := signed.Verify(&keys[current].PublicKey); err != nil {
			t.Fatalf("trial %d: token signed with a replaced key while the file holds key %d", trial, current)
		}
	}
}
