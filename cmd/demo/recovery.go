// A gateway whose database was restored: its state, and which policies in force
// after a recovery are an administrator's own choice, so that the launcher
// leaves them as they are.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	document "github.com/Alex-Zechariah-02/apiward/policy"
)

// recoveryState is the state and admission status of a gateway whose restored
// database waits for a recovery base.
const recoveryState = "recovery_required"

// revision is the part of a stored policy revision the launcher reads from the
// Admin API; Parent is 0 for a revision without one.
type revision struct {
	ID       int64           `json:"id"`
	Origin   string          `json:"origin"`
	Parent   int64           `json:"parent"`
	Document json.RawMessage `json:"document"`
}

// chosen reports whether an administrator put r in force after a recovery: a
// recovery base that denies everything, or a revision that does not descend
// from the genesis the launcher made. A recovery base has no parent, and the
// oldest kept revision has none either once the gateway pruned its history.
func (a *adminClient) chosen(r revision) (bool, error) {
	if r.Origin == recoveryOrigin {
		policy, err := document.Decode(r.Document)
		return err == nil && deniesAll(policy), err
	}
	for r.Parent != 0 {
		_, reply, err := a.send(http.MethodGet, fmt.Sprintf("/admin/revisions/%d", r.Parent), nil, nil, http.StatusOK)
		if err != nil {
			return false, err
		}
		var parent revision
		if err := json.Unmarshal(reply, &parent); err != nil {
			return false, err
		}
		r = parent
	}
	return r.Origin != genesisOrigin, nil
}

// deniesAll reports whether p admits no request, by the gateway's own rule for
// a recovery base: no public operation, and no permit for an allowed one.
func deniesAll(p document.Policy) bool {
	return !slices.ContainsFunc(p.Operations, func(op document.Operation) bool {
		return op.Access == document.AccessAllow && (op.Auth == document.AuthNone ||
			slices.ContainsFunc(p.Permits, func(permit document.Permit) bool { return permit.Operation == op.ID }))
	})
}
