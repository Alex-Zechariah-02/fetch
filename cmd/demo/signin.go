// Sign-ins at Fetch Accounts for the demo commands: one bounded request per
// account, and the checks its reply must pass.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

var errUnreadableReply = errors.New("Accounts answered the sign-in with no readable reply")
var errIncompleteReply = errors.New("Accounts answered the sign-in without a token, expires_at or the signed-in profile")

func accountLogin(origin, email string) (string, time.Time, error) {
	// Five seconds: an Accounts that does not answer fails the sign-in instead of hanging.
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, CheckRedirect: refuseRedirect}
	defer client.CloseIdleConnections()
	return loginWithClient(client, origin, email, "")
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// loginWithClient signs email in at the Accounts at origin; visitor, when
// not empty, is the client address X-Forwarded-For names.
func loginWithClient(client *http.Client, origin, email, visitor string) (token string, expires time.Time, err error) {
	request, err := http.NewRequest(http.MethodPost, origin+"/accounts/login", bytes.NewReader(marshal(map[string]string{"email": email, "password": services.DemoPassword})))
	if err != nil {
		return "", time.Time{}, err
	}
	request.GetBody = nil
	request.Header.Set("Content-Type", "application/json")
	if visitor != "" {
		request.Header.Set("X-Forwarded-For", visitor)
	}
	response, err := client.Do(request)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("Accounts did not answer: %w", err)
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	var reply struct {
		Token   string        `json:"token"`
		Expires time.Time     `json:"expires_at"`
		User    services.User `json:"user"`
	}
	if response.StatusCode != http.StatusOK {
		return "", time.Time{}, fmt.Errorf("Accounts refused the sign-in (status %d)", response.StatusCode)
	}
	// One JSON document of at most 64 KiB with only the members Accounts sends. The
	// decoder's text names the reply's members, so the error carries none of it.
	decoder := json.NewDecoder(io.LimitReader(response.Body, loginLimit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&reply) != nil {
		return "", time.Time{}, errUnreadableReply
	}
	if _, trailing := decoder.Token(); trailing != io.EOF {
		return "", time.Time{}, errUnreadableReply
	}
	if reply.Token == "" || reply.Expires.IsZero() || reply.User.Email != email {
		return "", time.Time{}, errIncompleteReply
	}
	return reply.Token, reply.Expires, nil
}
