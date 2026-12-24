// The first administrator's enrolment through the Admin API: the secret and
// password it needs, a new password while the gateway refuses the chosen one,
// and the command for a lost secret.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

func showEnrolment(state, gateway string) {
	fmt.Printf("If the administrator has not enrolled and the secret is lost, stop the gateway and run:\n  %q enrol --config %q --admin %s --permissions read,read_history,manage_subjects,manage_policy\nThen start the demonstration again and enter the new secret.\n", gateway, filepath.Join(state, configFile), upAdmin)
}

// bootstrapGateway enrolls the first administrator if needed and establishes
// genesis; choose asks for another password when the gateway refuses one.
func bootstrapGateway(admin *adminClient, state, secret, password string, choose func() (string, error)) error {
	if secret != "" {
		accepted, err := admin.enrolChosen(secret, password, choose)
		if err != nil {
			return err
		}
		password = accepted
	}
	if err := admin.signIn(password); err != nil {
		return err
	}
	defer admin.signOut(os.Stderr)
	fmt.Println("Establishing the baseline policy...")
	return admin.establishBaseline(state)
}

func bootstrapInput(ctx context.Context) (secret, password string, err error) {
	secret, err = readSecretLine(ctx, "Enrolment secret (not shown, press Enter if already enrolled): ")
	if err != nil {
		return "", "", err
	}
	if secret == "" {
		password, err = readSecretLine(ctx, passwordPrompt)
	} else {
		fmt.Println("Choose the password for the Dashboard administrator", upAdmin+".")
		password, err = choosePassword(ctx)
	}
	return secret, password, err
}

// enrolChosen enrols with password, or with the next one choose gives while
// the gateway refuses the password itself, and returns the accepted one. The
// gateway checks the password before the secret, so a refusal keeps the secret
// valid. An input without another answer ends with the refusal.
func (a *adminClient) enrolChosen(secret, password string, choose func() (string, error)) (string, error) {
	for {
		err := a.enrol(secret, password)
		if err == nil {
			return password, nil
		}
		reason := passwordReason(err)
		if reason == "" {
			return "", err
		}
		fmt.Printf("The gateway refuses this password (%s). Choose another one.\n", reason)
		next, inputErr := choose()
		if errors.Is(inputErr, io.EOF) {
			return "", err
		}
		if inputErr != nil {
			return "", inputErr
		}
		password = next
	}
}

func (a *adminClient) enrol(secret, password string) error {
	_, _, err := a.send(http.MethodPost, "/admin/enrol", marshal(map[string]string{"name": upAdmin, "secret": secret, "password": password}), nil, http.StatusCreated)
	return err
}

// passwordReason is the gateway's reason, such as too_common, when err is its
// refusal of an enrolment's password, or "".
func passwordReason(err error) string {
	var refused *statusError
	if !errors.As(err, &refused) || refused.status != http.StatusBadRequest {
		return ""
	}
	var answer struct {
		Field  string `json:"field"`
		Reason string `json:"reason"`
	}
	if json.Unmarshal(refused.body, &answer) != nil || answer.Field != "password" {
		return ""
	}
	return answer.Reason
}
