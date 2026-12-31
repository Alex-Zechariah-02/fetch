// The PEM files of an API and its signing key: all of a file counts, or it is refused.

package services

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The PEM reader goes past a damaged key, so a file with a damaged key and a whole one
// would sign with a key that the operator did not mean.
func TestSigningKeyFileHoldsOneWholeKey(t *testing.T) {
	t.Parallel()
	_, _, settings := accountService(t)
	path := filepath.Join(filepath.Dir(settings), "private.pem")
	whole, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	damaged := slices.Clone(whole)
	damaged[len(damaged)/2] = '!'
	for name, tc := range map[string]struct {
		file  []byte
		reads bool
	}{
		"one key":                    {whole, true},
		"a damaged key before it":    {slices.Concat(damaged, whole), false},
		"a cut key before it":        {slices.Concat(whole[:len(whole)/2], []byte("\n"), whole), false},
		"an empty line before it":    {slices.Concat([]byte("\n"), whole), true},
		"one with Windows line ends": {bytes.ReplaceAll(whole, []byte("\n"), []byte("\r\n")), true},
	} {
		if err := os.WriteFile(path, tc.file, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadSigningKey(settings); (err == nil) != tc.reads {
			t.Errorf("%s: %v, want it read: %t", name, err, tc.reads)
		}
	}
}

// The API would send a chain without its damaged certificate, and only the gateway would
// see it.
func TestPairReadsAllOrNothing(t *testing.T) {
	t.Parallel()
	ca, cert, key, _, _ := makeTestCAAndPair(t, "api")
	damage := func(block []byte) []byte {
		damaged := slices.Clone(block)
		damaged[len(damaged)/2] = '!'
		return damaged
	}
	for name, tc := range map[string]struct {
		cert, key []byte
		reads     bool
	}{
		"a whole chain":                {slices.Concat(cert, []byte("comment\n"), ca), key, true},
		"a whole key in the chain":     {slices.Concat(cert, key), key, true},
		"a damaged authority":          {slices.Concat(cert, damage(ca)), key, false},
		"a damaged one before it":      {slices.Concat(damage(ca), cert), key, false},
		"a damaged key before the key": {cert, slices.Concat(damage(key), key), false},
	} {
		if config, err := (ingressFiles{cert: tc.cert, key: tc.key, ca: ca}).config(); (err == nil) != tc.reads || (config != nil) != tc.reads {
			t.Errorf("%s: %v, want it read: %t", name, err, tc.reads)
		}
	}
}

// A rotation puts a second authority behind the first one. When it is damaged, its
// clients must not be missing without a word.
func TestAuthoritiesReadsAllOrNothing(t *testing.T) {
	t.Parallel()
	first, _, key, _, _ := makeTestCAAndPair(t, "first")
	second, _, _, _, _ := makeTestCAAndPair(t, "second")
	damaged := slices.Clone(second)
	damaged[len(damaged)/2] = '!'
	other := bytes.ReplaceAll(second, []byte("CERTIFICATE"), []byte("OTHER"))
	labelled := bytes.Replace(second, []byte("-----\n"), []byte("-----\nNote: x\n\n"), 1)
	for name, tc := range map[string]struct {
		file  []byte
		reads bool
	}{
		"one authority":             {first, true},
		"two authorities":           {slices.Concat(first, second), true},
		"a comment before each":     {slices.Concat([]byte("old\n"), first, []byte("new\n"), second), true},
		"a damaged second one":      {slices.Concat(first, damaged), false},
		"a cut second one":          {slices.Concat(first, second[:len(second)/2]), false},
		"a damaged first one":       {slices.Concat(damaged, first), false},
		"a cut first one":           {slices.Concat(second[:len(second)/2], []byte("\n"), first), false},
		"one under another name":    {slices.Concat(first, other), false},
		"one with a PEM header":     {slices.Concat(first, labelled), false},
		"a private key beside them": {slices.Concat(first, key), false},
		"no authority":              {[]byte("\n"), false},
	} {
		if pool, err := authorities(tc.file); (err == nil) != tc.reads || (pool != nil) != tc.reads {
			t.Errorf("%s: %v, want it read: %t", name, err, tc.reads)
		}
	}
}
