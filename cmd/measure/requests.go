// The measured requests: the conditions Orders is reached under and one timed
// wallet call.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

// condition is one way of reaching Orders. Without a token the caller's
// identity is set by hand in the headers a gateway would set.
type condition struct {
	name, origin, token string
}

// protected reports whether the condition checks requests: only a protected
// condition sends a token and answers with a request ID.
func (c condition) protected() bool {
	return c.token != ""
}

// wallet times one read: from just before the request to the end of the
// body. A protected condition must answer with a request ID.
func wallet(client *http.Client, c condition, subject string, clock sampleClock) (float64, int64, error) {
	request, err := http.NewRequest(http.MethodGet, c.origin+"/orders/wallet", nil)
	if err != nil {
		return 0, 0, err
	}
	if c.protected() {
		request.Header.Set("Authorization", "Bearer "+c.token)
	} else {
		request.Header.Set(policy.SubjectHeader, subject)
		request.Header.Set(policy.RolesHeader, "CUSTOMER")
	}
	started, err := clock.read()
	if err != nil {
		return 0, 0, err
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, 0, fmt.Errorf("wallet request (%s) did not answer: %w", c.name, err)
	}
	// A wallet answer is one balance; above 4 KiB it is not the wallet.
	body, readErr := io.ReadAll(io.LimitReader(response.Body, walletLimit+1))
	closeErr := response.Body.Close()
	ended, clockErr := clock.read()
	if clockErr != nil {
		return 0, 0, clockErr
	}
	if ended <= started {
		return 0, 0, errors.New("measurement clock did not advance; no measurement emitted")
	}
	elapsed := float64(ended-started) * 1000 / clock.frequency
	if readErr != nil || closeErr != nil || len(body) > walletLimit || response.StatusCode != http.StatusOK || response.Header.Get("X-Service") != "orders" || c.protected() && response.Header.Get("X-Request-Id") == "" {
		return 0, 0, fmt.Errorf("wallet request (%s) failed or had an invalid service response (status %d); no measurement emitted", c.name, response.StatusCode)
	}
	var reply struct {
		Balance *int64 `json:"balance_sen"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&reply) != nil || reply.Balance == nil {
		return 0, 0, errors.New("wallet answer has an invalid shape; no measurement emitted")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return 0, 0, errors.New("wallet answer has trailing data; no measurement emitted")
	}
	return elapsed, *reply.Balance, nil
}
