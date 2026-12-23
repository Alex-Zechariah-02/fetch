// Tests of the first-run password prompt: it asks again for a password the
// gateway would refuse, so a bad choice never costs a build. Its length rule is
// checked against the real gateway.

package main

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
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
			password, err := choosePasswordFrom(t.Context(), bufio.NewReader(strings.NewReader(c.input)))
			if c.accepted && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !c.accepted && !errors.Is(err, io.EOF) {
				t.Fatalf("accepted a %d-byte password, want a second prompt", len(password))
			}
		})
	}
}

// TestPasswordPromptMatchesTheGateway offers passwords at the prompt's length
// limits to the prompt and to the real gateway: both must give one verdict.
func TestPasswordPromptMatchesTheGateway(t *testing.T) {
	t.Parallel()
	gateway := buildGateway(t)
	state, _ := demoInstall(t, gateway)
	host := "127.0.0.62"
	running, _ := runGateway(t, gateway, state, host, nil)
	address := host + ":9441"
	if err := running.awaitListening(t.Context(), []string{address}, time.Now().Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	admin := adminAt(address)
	// An uncommon text: the gateway also refuses common passwords, which the prompt does not check.
	plain := strings.Repeat("Vq7#Zx9!", maxPassword)
	// The gateway locks a name at five wrong secrets, so at most four of these may be acceptable.
	for _, c := range []struct{ name, password string }{
		{"one character under the minimum", plain[:minPassword-1]},
		{"the minimum", plain[:minPassword]},
		{"the maximum", plain[:maxPassword]},
		{"one byte over the maximum", plain[:maxPassword+1]},
		{"three-byte characters, one under the minimum", strings.Repeat("€", minPassword-1)},
		{"three-byte characters, the minimum", strings.Repeat("€", minPassword)},
		{"three-byte characters over the maximum bytes", strings.Repeat("€", maxPassword/3+1)},
	} {
		// The gateway checks the password before the secret, so a wrong secret
		// shows its verdict on the password and enrols nobody.
		answer := admin.enrol("not-the-secret", c.password)
		if answer == nil {
			t.Fatalf("%s: the gateway enrolled with a wrong secret", c.name)
		}
		var accepted bool
		switch text := answer.Error(); {
		case strings.Contains(text, ": 401 "):
			accepted = true
		case strings.Contains(text, ": 400 ") && (strings.Contains(text, "too_short") || strings.Contains(text, "too_long")):
		default:
			t.Fatalf("%s: the gateway gave no verdict on the length: %v", c.name, answer)
		}
		_, err := choosePasswordFrom(t.Context(), bufio.NewReader(strings.NewReader(c.password+"\n"+c.password+"\n")))
		if err != nil && !errors.Is(err, io.EOF) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if (err == nil) != accepted {
			t.Errorf("%s (%d bytes): the prompt accepts it: %t, the gateway: %t", c.name, len(c.password), err == nil, accepted)
		}
	}
}
