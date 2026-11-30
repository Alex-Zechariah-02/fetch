// Tests of the first-run password prompt: it asks again for a password the
// gateway would refuse, so a bad choice never costs a build.

package main

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestChoosePasswordCountsCharacters(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		accepted bool
	}{
		{"fifteen plain characters", "fifteen-letters\nfifteen-letters\n", true},
		{"fifteen bytes in five characters", "€€€€€\n€€€€€\n", false},
		{"fifteen three-byte characters", strings.Repeat("€", 15) + "\n" + strings.Repeat("€", 15) + "\n", true},
		{"over 256 bytes", strings.Repeat("a", 257) + "\n" + strings.Repeat("a", 257) + "\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			password, err := choosePasswordFrom(bufio.NewReader(strings.NewReader(c.input)))
			if c.accepted && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !c.accepted && !errors.Is(err, io.EOF) {
				t.Fatalf("accepted a %d-byte password, want a second prompt", len(password))
			}
		})
	}
}
