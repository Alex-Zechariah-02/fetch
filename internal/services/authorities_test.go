// The client CA file of an API: all of it counts, or the API refuses it.

package services

import (
	"slices"
	"testing"
)

// A rotation puts a second authority behind the first one. When it is damaged, its
// clients must not be missing without a word.
func TestAuthoritiesReadsAllOrNothing(t *testing.T) {
	t.Parallel()
	first, _, key, _, _ := makeTestCAAndPair(t, "first")
	second, _, _, _, _ := makeTestCAAndPair(t, "second")
	damaged := slices.Clone(second)
	damaged[len(damaged)/2] = '!'
	for name, tc := range map[string]struct {
		file  []byte
		reads bool
	}{
		"one authority":             {first, true},
		"two authorities":           {slices.Concat(first, second), true},
		"a comment before each":     {slices.Concat([]byte("old\n"), first, []byte("new\n"), second), true},
		"a damaged second one":      {slices.Concat(first, damaged), false},
		"a cut second one":          {slices.Concat(first, second[:len(second)/2]), false},
		"a private key beside them": {slices.Concat(first, key), false},
		"no authority":              {[]byte("\n"), false},
	} {
		if pool, err := authorities(tc.file); (err == nil) != tc.reads || (pool != nil) != tc.reads {
			t.Errorf("%s: %v, want it read: %t", name, err, tc.reads)
		}
	}
}
