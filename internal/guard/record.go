// One security log line: its fields and its encoding as one JSON line.

package guard

import (
	"encoding/json"
	"time"
)

// record is one security log line. Tokens, bodies and queries are never
// recorded.
type record struct {
	Seq          uint64    `json:"seq"`
	Time         time.Time `json:"time"`
	Kind         kind      `json:"kind"`
	RequestID    string    `json:"request_id,omitempty"`
	API          string    `json:"api,omitempty"`
	Stage        stage     `json:"stage,omitempty"`
	Decision     decision  `json:"decision,omitempty"`
	Status       int       `json:"status,omitempty"`
	Error        string    `json:"error,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Method       string    `json:"method,omitempty"`
	Path         string    `json:"path,omitempty"`
	Operation    string    `json:"operation,omitempty"`
	Subject      string    `json:"subject,omitempty"`
	Roles        []string  `json:"roles,omitempty"`
	IgnoredRoles []string  `json:"ignored_roles,omitempty"`
	Client       string    `json:"client_address,omitempty"`
	DurationMS   float64   `json:"duration_ms,omitempty"`
	Lost         uint64    `json:"lost,omitempty"`
	Accounts     int       `json:"accounts,omitempty"` // blocked list size after a replacement
	// First, Counts and Addresses are a refusal summary's interval start,
	// counts by reason and busiest client addresses.
	First     time.Time         `json:"first,omitzero"`
	Counts    map[string]uint64 `json:"counts,omitempty"`
	Addresses []addressCount    `json:"addresses,omitempty"`
	// File names a log file in log.archived, log.evicted and log.recovered,
	// with its size, SHA-256 and last record time (First is its first);
	// Archived is a compressed size, Target where the file was or went and
	// Offset the end of a replaced file's last synced batch. In
	// blocked.replaced Digest is the SHA-256 of the new blocked.json.
	File     string    `json:"file,omitempty"`
	Bytes    int64     `json:"bytes,omitempty"`
	Digest   string    `json:"sha256,omitempty"`
	Last     time.Time `json:"last,omitzero"`
	Archived int64     `json:"archived_bytes,omitempty"`
	Target   string    `json:"target,omitempty"`
	Offset   int64     `json:"offset,omitempty"`
}

// Targets of a file in log.archived and log.evicted: where it was or went.
const (
	targetLive    = "live"
	targetArchive = "archive"
)

// kind is a record's event, stage the check that decided a request and
// decision what it decided; each holds only the values below.
type (
	kind     string
	stage    string
	decision string
)

// The record vocabulary.
const (
	kindRejected  kind = "request.rejected"
	kindAdmitted  kind = "request.admitted"
	kindHandled   kind = "request.handled"
	kindSummary   kind = "audit.ingress_summary"
	kindLoss      kind = "log.loss"
	kindBlocked   kind = "blocked.replaced"
	kindEvicted   kind = "log.evicted"
	kindArchived  kind = "log.archived"
	kindRecovered kind = "log.recovered"

	stageJWT        stage = "jwt"
	stageRBAC       stage = "rbac"
	stageRate       stage = "rate"
	stageBody       stage = "body"
	stageValidation stage = "validation"
	stageLog        stage = "log"
	stageHandler    stage = "handler"

	decisionReject  decision = "reject"
	decisionAdmit   decision = "admit"
	decisionHandled decision = "handled"
	decisionFailed  decision = "failed"
)

// owed reports whether the loss of a record of kind k makes the stop incomplete. The
// loss count answers for refusals, and an admission that is not saved refuses its
// request.
func (k kind) owed() bool {
	return k != kindRejected && k != kindSummary && k != kindAdmitted
}

func appendRecord(buffer []byte, r *record) []byte {
	line, err := json.Marshal(r)
	if err != nil {
		panic(err) // a record holds only strings, numbers and times
	}
	return append(append(buffer, line...), '\n')
}
