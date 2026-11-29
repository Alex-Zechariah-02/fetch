// The demonstration's baseline policy through the Admin API: the first
// administrator and the deny-all genesis, the baseline's confirmed
// activation, and a later launch finishing what an interrupted one left,
// decided from the gateway's own status.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// confirmedFile marks a deployment whose baseline the launcher confirmed, so
// later launches need no sign-in; without it a launch reads the gateway's
// status to learn what is left.
const confirmedFile = "baseline.confirmed"

// genesisConfirmed is the confirmed revision the deny-all genesis makes.
const genesisConfirmed = 1

const passwordPrompt = "Password of the Dashboard administrator " + upAdmin + " (not shown): "

// bootstrapGateway gives a gateway without a policy its first administrator
// (enrolled on a first run, otherwise asked for) and its baseline policy.
func bootstrapGateway(admin *adminClient, state string, firstRun bool, secret, password string) error {
	if firstRun {
		if err := admin.enrol(secret, password); err != nil {
			return err
		}
	} else {
		fmt.Println("This demonstration has no policy yet.")
		var err error
		if password, err = readSecretLine(passwordPrompt); err != nil {
			return err
		}
	}
	if err := admin.signIn(password); err != nil {
		if firstRun {
			return err
		}
		return fmt.Errorf("%w\nIf the earlier setup never finished, start over with: go run ./cmd/demo up -fresh", err)
	}
	defer admin.signOut(os.Stderr)
	fmt.Println("Establishing the baseline policy...")
	return admin.establishBaseline(state)
}

// resumeGateway finishes the baseline of a gateway that already has a policy
// when no launch confirmed it yet: it asks for the administrator's password
// and lets the gateway's status decide.
func resumeGateway(admin *adminClient, state string, ask func() (string, error)) error {
	confirmed, err := baselineConfirmed(state)
	if err != nil || confirmed {
		return err
	}
	fmt.Println("The setup of this demonstration may have stopped before its baseline policy was confirmed.")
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

// finishBaseline activates and confirms the baseline when only the deny-all
// genesis is confirmed, refuses while an activation waits for its decision,
// and otherwise takes the baseline as confirmed; it then writes the marker.
func (a *adminClient) finishBaseline(state string) error {
	current, err := a.authority()
	if err != nil {
		return err
	}
	if current.Provisional != 0 {
		return fmt.Errorf("a policy activation waits for confirmation until %s: confirm or roll it back on the Dashboard's Changes page, then start the demonstration again", current.Deadline.Local().Format(time.DateTime))
	}
	if current.Confirmed == genesisConfirmed {
		fmt.Println("Establishing the baseline policy...")
		if err := a.activateBaseline(state); err != nil {
			return err
		}
	}
	return markConfirmed(state)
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
		return current, errors.New("the gateway could not read its stored policy; see its log, then start the demonstration again")
	}
	return current, nil
}

// baselineConfirmed reports whether a launch confirmed state's baseline.
func baselineConfirmed(state string) (bool, error) {
	_, err := os.Lstat(filepath.Join(state, confirmedFile))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func markConfirmed(state string) error {
	// 0600: only the running user's later launches read it.
	return os.WriteFile(filepath.Join(state, confirmedFile), []byte("baseline policy confirmed by demo up\n"), 0o600)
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
	return a.activateBaseline(state)
}

// activateBaseline activates the baseline document setup wrote into state
// against the confirmed revision and confirms it.
func (a *adminClient) activateBaseline(state string) error {
	baselineDocument, err := compactFile(filepath.Join(state, baselineFile))
	if err != nil {
		return err
	}
	confirmed, _, err := a.send(http.MethodGet, "/admin/policy", nil, nil, http.StatusOK)
	if err != nil {
		return err
	}
	revision := confirmed.Header.Get("ETag")
	baseline, err := a.stage(baselineDocument, revision)
	if err != nil {
		return err
	}
	// 300 s is generous: the confirm follows within two calls, each capped at 30 s.
	activation := map[string]any{"candidate": baseline.ID, "checksum": baseline.Checksum, "confirm_within_seconds": 300}
	if _, _, err := a.send(http.MethodPost, "/admin/provisional", marshal(activation), mutationHeaders(revision), http.StatusOK); err != nil {
		return err
	}

	provisional, reply, err := a.send(http.MethodGet, "/admin/provisional", nil, nil, http.StatusOK)
	if err != nil {
		return err
	}
	var waiting struct {
		Activation struct {
			Revision int64 `json:"revision"`
		} `json:"activation"`
	}
	if err := json.Unmarshal(reply, &waiting); err != nil {
		return err
	}
	confirm := marshal(map[string]int64{"revision": waiting.Activation.Revision})
	_, _, err = a.send(http.MethodPost, "/admin/provisional/confirm", confirm, mutationHeaders(provisional.Header.Get("ETag")), http.StatusOK)
	return err
}
