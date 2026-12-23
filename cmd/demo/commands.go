// Demo commands for a running stack: a demo account token from Fetch
// Accounts and a reset of every service's seed.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	document "github.com/Alex-Zechariah-02/apiward/policy"
	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

const (
	maxControlBody = 1 << 20
)

// token obtains a demo account token from Fetch Accounts. It never reads a
// private key or changes token claims or lifetime.
func token(args []string) error {
	set := flag.NewFlagSet("token", flag.ContinueOnError)
	subject := set.String("subject", "", "seeded demo account ID")
	// Only the default is accepted: Accounts' lifetime is fixed, and the flag lets a script state it.
	ttl := set.Duration("ttl", maxTokenTTL, "fixed Accounts token lifetime")
	dir, err := parse(set, args)
	if err != nil {
		return err
	}
	if err = checkDemo(dir); err != nil {
		return err
	}
	if !document.IsSubjectID(*subject) || *ttl != maxTokenTTL {
		return fmt.Errorf("use a seeded subject and the fixed %v lifetime", maxTokenTTL)
	}
	compact, expires, err := accountToken(*subject)
	if err != nil {
		return err
	}
	fmt.Println(compact)
	fmt.Fprintf(os.Stderr, "token for %s, expires %s\n", *subject, expires.UTC().Format(time.RFC3339))
	return nil
}

func accountToken(subject string) (string, time.Time, error) {
	for _, user := range services.Users() {
		if user.ID == subject {
			accounts, err := serviceListen("accounts")
			if err != nil {
				return "", time.Time{}, err
			}
			return accountLogin("http://"+accounts, user.Email)
		}
	}
	return "", time.Time{}, errors.New("unknown demo account")
}

// reset restores each service's seed through its isolated protected control.
func reset(args []string) error {
	dir, err := parse(flag.NewFlagSet("reset", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err = checkDemo(dir); err != nil {
		return err
	}
	secret, err := os.ReadFile(filepath.Join(dir, secretFile))
	if err != nil {
		return err
	}
	// A wedged control listener must not hang the reset: 10s ends the request, its outcome unknown.
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: refuseRedirect}
	defer client.CloseIdleConnections()
	return resetAll(client, resetOrder(fetchServices), strings.TrimSpace(string(secret)))
}

// resetOrder lists the services that call another first, then the rest, each
// group in list order: Orders' reset releases its stock reservations at
// Inventory, so Inventory's own reset comes after and clears those calls.
func resetOrder(list []demoService) []demoService {
	callers := services.Callers()
	var first, rest []demoService
	for _, service := range list {
		if slices.Contains(callers, service.name) {
			first = append(first, service)
		} else {
			rest = append(rest, service)
		}
	}
	return append(first, rest...)
}

// resetError keeps the joined reset text while carrying each failed service.
type resetError struct {
	services []string
	errs     []error
}

func (e *resetError) Error() string {
	lines := make([]string, len(e.services))
	for i := range e.services {
		lines[i] = fmt.Sprintf("resetting %s: %v", e.services[i], e.errs[i])
	}
	return strings.Join(lines, "\n")
}

func (e *resetError) Unwrap() []error {
	return e.errs
}

// resetAll resets every one of services, trying each even after a failure,
// and names every service that failed.
func resetAll(client *http.Client, services []demoService, secret string) error {
	var failure resetError
	for _, service := range services {
		digest, err := resetService(client, service, secret)
		if err != nil {
			failure.services = append(failure.services, service.name)
			failure.errs = append(failure.errs, err)
			continue
		}
		fmt.Printf("%-9s %s seed restored\n", service.name, digest)
	}
	if len(failure.services) == 0 {
		return nil
	}
	return &failure
}

// resetService restores one service's seed and returns the seed's digest.
func resetService(client *http.Client, service demoService, secret string) (string, error) {
	request, err := http.NewRequest(http.MethodPost, "http://"+service.control+services.ResetPath, http.NoBody)
	if err != nil {
		return "", err
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := client.Do(request)
	if err != nil {
		return "", fmt.Errorf("no answer; its reset outcome is unknown: %w", err)
	}
	var state services.State
	// A reset answer is a small state object, so maxControlBody bounds the read from a broken listener.
	dec := json.NewDecoder(io.LimitReader(response.Body, maxControlBody))
	dec.DisallowUnknownFields()
	decodeErr := dec.Decode(&state)
	closeErr := response.Body.Close()
	hash, hashErr := hex.DecodeString(state.SHA256)
	if response.StatusCode != http.StatusOK || decodeErr != nil || state.Service != service.name || hashErr != nil || len(hash) != sha256.Size {
		return "", errors.Join(fmt.Errorf("invalid reset answer, status %d", response.StatusCode), closeErr)
	}
	return state.SHA256, closeErr
}
