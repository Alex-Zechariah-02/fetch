// The demonstration's baseline policy through the Admin API: the first
// administrator and the deny-all genesis, the baseline's confirmed
// activation, and a later launch finishing what an interrupted one left,
// decided from the gateway's own status.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	document "github.com/Alex-Zechariah-02/apiward/policy"
)

// The origins the gateway's policy answer reports for a deny-all confirmed
// revision, the genesis or the recovery base; every other named origin is an
// administrator's publication.
const (
	genesisOrigin  = "genesis"
	recoveryOrigin = "recovery_base"
)

const passwordPrompt = "Password of the Dashboard administrator " + upAdmin + " (not shown): "

var (
	errActivationWaiting = errors.New("a policy activation waits for confirmation")
	errNoRevision        = errors.New("the gateway status has no valid confirmed revision")
	errPolicyMismatch    = errors.New("does not match")
	errStoredUnreadable  = errors.New("the gateway could not read its stored policy")
)

func prepareGateway(ctx context.Context, state, gateway, secret, password string) error {
	admin := newAdminClient()
	mode, err := admin.health(ctx)
	if err != nil {
		return err
	}
	switch mode {
	case "normal":
		return resumeGateway(admin, state, func() (string, error) { return readSecretLine(ctx, passwordPrompt) })
	case recoveryState:
		fmt.Println("The gateway needs recovery: sign in to the Dashboard and establish a recovery base on the Changes page.")
		return nil
	case "bootstrap_locked":
	default:
		return fmt.Errorf("the gateway reports state %q", mode)
	}
	if secret == "" {
		showEnrolment(state, gateway)
		secret, password, err = bootstrapInput(ctx)
		if err != nil {
			return err
		}
	}
	if err := bootstrapGateway(admin, state, secret, password, func() (string, error) { return choosePassword(ctx) }); err != nil {
		return err
	}
	return markConfirmed(state)
}

// resumeGateway finishes the baseline of a gateway that already has a policy
// when no launch confirmed it yet: it asks for the administrator's password
// and lets the gateway's status decide.
func resumeGateway(admin *adminClient, state string, ask func() (string, error)) error {
	confirmed, err := baselineConfirmed(state)
	if err != nil || confirmed {
		return err
	}
	if err := signInBaseline(admin, state, ask); err != nil {
		return err
	}
	return markConfirmed(state)
}

func signInBaseline(admin *adminClient, state string, ask func() (string, error)) error {
	password, err := ask()
	if err != nil {
		return err
	}
	if err := admin.signIn(password); err != nil {
		return err
	}
	defer admin.signOut(os.Stderr)
	return admin.finishBaseline(state)
}

// finishBaseline resumes only from a verified deny-all base or confirmed
// baseline, decided by the origin the policy answer reports.
func (a *adminClient) finishBaseline(state string) error {
	current, err := a.authority()
	if err != nil {
		return err
	}
	if current.Provisional != 0 {
		return fmt.Errorf("%w until %s: confirm or roll it back on the Dashboard's Changes page, then start the demonstration again", errActivationWaiting, current.Deadline.Local().Format(time.DateTime))
	}
	if current.Confirmed <= 0 {
		return errNoRevision
	}
	header, reply, err := a.send(http.MethodGet, policyPath, nil, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var answer revision
	if err := json.Unmarshal(reply, &answer); err != nil {
		return err
	}
	tag := header.Get("ETag")
	if answer.ID != current.Confirmed || tag != fmt.Sprintf(`"r%d"`, current.Confirmed) {
		return errors.New("the confirmed revision changed while reading it; retry setup")
	}
	name := baselineFile
	if answer.Origin == genesisOrigin || answer.Origin == recoveryOrigin {
		name = denyAllFile
	}
	if err := checkPolicy(filepath.Join(state, name), current.Confirmed, answer.Document); err != nil {
		if !errors.Is(err, errPolicyMismatch) {
			return err
		}
		chosen, readErr := a.chosen(answer)
		if readErr != nil || !chosen {
			return errors.Join(err, readErr)
		}
		fmt.Println("The policy an administrator put in force after the recovery stays as it is.")
		return nil
	}
	if name == baselineFile {
		return nil
	}
	fmt.Println("Establishing the baseline policy...")
	return a.activateBaseline(state, tag, current.Confirmed)
}

// checkPolicy verifies the confirmed revision's stored document equals file,
// the policy document the revision's origin must hold.
func checkPolicy(file string, confirmed int64, stored json.RawMessage) error {
	want, err := compactFile(file)
	if err != nil {
		return err
	}
	expected, err := document.Decode(want)
	if err != nil {
		return err
	}
	actual, err := document.Decode(stored)
	if err != nil {
		return err
	}
	if !bytes.Equal(marshal(expected), marshal(actual)) {
		return fmt.Errorf("confirmed revision %d %w %s; review the policy in the Dashboard", confirmed, errPolicyMismatch, filepath.Base(file))
	}
	return nil
}

// authority is the stored policy authority GET /admin/status reports.
type authority struct {
	Confirmed   int64     `json:"confirmed"`
	Provisional int64     `json:"provisional"`
	Deadline    time.Time `json:"deadline"`
	Stored      string    `json:"stored_authority"`
}

func (a *adminClient) authority() (authority, error) {
	var current authority
	_, reply, err := a.send(http.MethodGet, "/admin/status", nil, nil, http.StatusOK)
	if err != nil {
		return current, err
	}
	if err := json.Unmarshal(reply, &current); err != nil {
		return current, err
	}
	// The member is set only when the read failed; the revisions are then unknown, not absent.
	if current.Stored != "" {
		return current, fmt.Errorf("%w; see its log, then start the demonstration again", errStoredUnreadable)
	}
	return current, nil
}

// establishBaseline makes the demonstration's deny-all document the first
// policy, then activates the baseline, as the Dashboard's Changes page would.
func (a *adminClient) establishBaseline(state string) error {
	denyAllDocument, err := compactFile(filepath.Join(state, denyAllFile))
	if err != nil {
		return err
	}
	first, err := a.stage(denyAllDocument, genesisRevision)
	if err != nil {
		return err
	}
	genesis := map[string]any{"candidate": first.ID, "checksum": first.Checksum}
	if _, _, err := a.send(http.MethodPost, "/admin/genesis", marshal(genesis), nil, http.StatusOK); err != nil {
		return err
	}
	return a.finishBaseline(state)
}

// activateBaseline activates the baseline document setup wrote into state
// against the confirmed revision and confirms it.
func (a *adminClient) activateBaseline(state, tag string, confirmed int64) error {
	baselineDocument, err := compactFile(filepath.Join(state, baselineFile))
	if err != nil {
		return err
	}
	baseline, err := a.stage(baselineDocument, tag)
	if err != nil {
		return err
	}
	// 300 s is generous: the confirm follows within two calls, each capped at 30 s.
	activation := map[string]any{"candidate": baseline.ID, "checksum": baseline.Checksum, "confirm_within_seconds": 300}
	header, reply, err := a.send(http.MethodPost, "/admin/provisional", marshal(activation), mutationHeaders(tag), http.StatusOK)
	if err != nil {
		return err
	}
	var waiting struct {
		Revision int64 `json:"provisional"`
	}
	if err := json.Unmarshal(reply, &waiting); err != nil {
		return err
	}
	if waiting.Revision <= confirmed || header.Get("ETag") != tag {
		return errors.New("the gateway did not identify the baseline activation")
	}
	confirm := marshal(map[string]int64{"revision": waiting.Revision})
	_, reply, err = a.send(http.MethodPost, "/admin/provisional/confirm", confirm, mutationHeaders(tag), http.StatusOK)
	if err != nil {
		return err
	}
	var result struct {
		Revision    int64  `json:"revision"`
		Disposition string `json:"disposition"`
	}
	if err := json.Unmarshal(reply, &result); err != nil {
		return err
	}
	if result.Revision != waiting.Revision || result.Disposition != "confirmed" {
		return errors.New("the gateway did not confirm the baseline activation")
	}
	return nil
}
