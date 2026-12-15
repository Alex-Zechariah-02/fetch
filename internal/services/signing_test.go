// The signing key cache never keeps a key under the stamp of a later file:
// a load pairs each file's bytes with that file's stamp, an unchanged key is
// reused, and once replacements stop the next token is signed with the key
// on disk.

package services

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Alex-Zechariah-02/fetch/internal/trusted"
)

// signingFiles writes key 0 and settings naming it into a new folder and
// returns the settings path, the key path, both keys and their PEM files,
// whose encodings differ in size so their stamps differ.
func signingFiles(t *testing.T) (string, string, []*rsa.PrivateKey, [][]byte) {
	t.Helper()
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
	if err := install(private, blobs[0]); err != nil {
		t.Fatal(err)
	}
	document, err := json.Marshal(map[string]string{"kid": "fetch-test-a", "private_key_file": private})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, document, 0o600); err != nil {
		t.Fatal(err)
	}
	return settings, private, keys, blobs
}

// install replaces the file at path with blob by a rename, as an operator's key rotation does.
func install(path string, blob []byte) error {
	next := path + ".next"
	if err := os.WriteFile(next, blob, 0o600); err != nil {
		return err
	}
	return os.Rename(next, path)
}

// signsWith reports whether the held key signs tokens that key verifies.
func signsWith(t *testing.T, held *signingKey, key *rsa.PrivateKey) bool {
	t.Helper()
	signed, err := held.signer.Sign([]byte("probe"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = signed.Verify(&key.PublicKey)
	return err == nil
}

func TestSigningCacheFollowsReplacedKey(t *testing.T) {
	t.Parallel()
	settings, private, keys, blobs := signingFiles(t)
	current, replaced := 0, 0
	for trial := range 300 {
		var cache signerCache
		var wg sync.WaitGroup
		var cause error
		wg.Go(func() { _, cause = cache.current(settings) })
		// A rename over a key file a load holds open fails on Windows; the next trial tries again.
		if install(private, blobs[1-current]) == nil {
			current = 1 - current
			replaced++
		}
		wg.Wait()
		if cause != nil && !replacing(cause) {
			t.Fatal(cause)
		}
		held, err := cache.current(settings)
		if err != nil {
			t.Fatal(err)
		}
		if !signsWith(t, held, keys[current]) {
			t.Fatalf("trial %d: token signed with a replaced key while the file holds key %d", trial, current)
		}
	}
	if replaced == 0 {
		t.Fatal("no replacement landed, so the trials proved nothing")
	}
}

func TestSigningCacheReusesUnchangedKey(t *testing.T) {
	t.Parallel()
	settings, private, keys, blobs := signingFiles(t)
	var cache signerCache
	first, err := cache.current(settings)
	if err != nil {
		t.Fatal(err)
	}
	again, err := cache.current(settings)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Fatal("an unchanged key was loaded again")
	}
	if err := install(private, blobs[1]); err != nil {
		t.Fatal(err)
	}
	next, err := cache.current(settings)
	if err != nil {
		t.Fatal(err)
	}
	if !signsWith(t, next, keys[1]) || signsWith(t, next, keys[0]) {
		t.Fatal("the replaced key still signs")
	}
}

// TestSigningCacheFollowsAReplacementWithTheSameStamp replaces the key with
// another key of the same encoded size and restores the old modification
// time, as a copy that keeps times does: the next token uses the new key.
func TestSigningCacheFollowsAReplacementWithTheSameStamp(t *testing.T) {
	t.Parallel()
	settings, private, keys, blobs := signingFiles(t)
	var same []byte
	var replacement *rsa.PrivateKey
	// PKCS#8 encodings of 2048-bit keys differ by a few bytes: some of 40 keys match the first key's size.
	for range 40 {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		if blob := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}); len(blob) == len(blobs[0]) {
			same, replacement = blob, key
			break
		}
	}
	if same == nil {
		t.Fatal("no key of the same encoded size in 40 tries")
	}
	var cache signerCache
	first, err := cache.current(settings)
	if err != nil {
		t.Fatal(err)
	}
	if !signsWith(t, first, keys[0]) {
		t.Fatal("the first key does not sign")
	}
	before, err := os.Stat(private)
	if err != nil {
		t.Fatal(err)
	}
	if err := install(private, same); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(private, before.ModTime(), before.ModTime()); err != nil {
		t.Fatal(err)
	}
	if now, err := stampOf(private); err != nil || now != first.key {
		t.Fatalf("the replacement's stamp %v (%v) differs from the loaded %v: the case is not set up", now, err, first.key)
	}
	next, err := cache.current(settings)
	if err != nil {
		t.Fatal(err)
	}
	if !signsWith(t, next, replacement) || signsWith(t, next, keys[0]) {
		t.Fatal("a replacement with the same size and modification time kept the old key")
	}
}

// TestReadStampedPairsBytesWithTheirFile replaces the file after readStamped
// opened and stamped it and before it reads: the bytes and the stamp it
// returns are both the opened file's, and the next read returns the new pair.
func TestReadStampedPairsBytesWithTheirFile(t *testing.T) {
	t.Parallel()
	_, private, _, blobs := signingFiles(t)
	before, err := os.Stat(private)
	if err != nil {
		t.Fatal(err)
	}
	var replaced error
	data, got, err := readStamped(private, func(info os.FileInfo) error {
		replaced = install(private, blobs[1])
		return trusted.Private(info)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, blobs[0]) || got != (stamp{before.Size(), before.ModTime()}) {
		t.Fatalf("the first read returned %d bytes with stamp %v, want the opened file's", len(data), got)
	}
	if replaced != nil {
		if !refused(replaced) {
			t.Fatalf("installing the replacement: %v", replaced)
		}
		t.Logf("replacement refused while the file was open: %v", replaced)
		return
	}
	after, err := os.Stat(private)
	if err != nil {
		t.Fatal(err)
	}
	data, got, err = readStamped(private, trusted.Private)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, blobs[1]) || got != (stamp{after.Size(), after.ModTime()}) {
		t.Fatalf("the next read returned %d bytes with stamp %v, want the replacement", len(data), got)
	}
}
