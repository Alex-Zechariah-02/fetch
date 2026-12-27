// The records of the decision machine: a stopped guard's log holds each answer
// that it gave, and nothing else.

package guard

import (
	"errors"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"pgregory.net/rapid"
)

// stop ends the run and compares its log with the answers that it gave.
func (m *decisionMachine) stop(t *rapid.T) {
	stopped := m.guard.Close()
	active := filepath.Join(m.dir, LogFile("orders"))
	file, err := readLogFile(active)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	counts := map[string]uint64{}
	var replaced []string
	for _, line := range file.lines {
		r, err := decodeLine(line)
		if err != nil {
			t.Fatal(err)
		}
		switch r.Kind {
		case kindSummary:
			for reason, n := range r.Counts {
				counts[reason] += n
			}
		case kindBlocked:
			replaced = append(replaced, r.Digest)
		case kindRejected, kindAdmitted, kindHandled, kindLoss, kindEvicted, kindArchived, kindRecovered:
			m.recorded(t, r)
		}
	}
	// Only a replaced list whose client left can lack its record, and the stop says so.
	missing := uint64(len(m.replaced) - len(replaced)) // #nosec G115 -- recordedAll refuses more records than lists
	var end *stopError
	if named := errors.As(stopped, &end); named != (missing > 0) || named && (end.late || end.unsaved > 0 || end.cause != nil || len(end.refused) != 1 || end.refused[kindBlocked] != missing) {
		t.Fatalf("the stop = %v, with %d lists that have no record", stopped, missing)
	}
	for id, left := range m.records {
		if len(left) > 0 {
			t.Fatalf("request %s has no record of %+v", id, left[0])
		}
	}
	if !maps.Equal(counts, m.counts) || !recordedAll(m.replaced, replaced) {
		t.Fatalf("summaries count %v, want %v; lists replaced %v, want %v", counts, m.counts, replaced, m.replaced)
	}
}

// recorded matches one record with the answer to its request. A served
// request has its admission first and its outcome after it; an abandoned one
// can have an admission before the refusal that supersedes it.
func (m *decisionMachine) recorded(t *rapid.T, r record) {
	left := m.records[r.RequestID]
	if len(left) == 0 {
		t.Fatalf("a record of no answer: %+v", r)
	}
	want := left[0]
	if r.Operation != want.operation || r.Subject != want.subject || !slices.Equal(r.Roles, want.roles) || !slices.Equal(r.IgnoredRoles, want.others) {
		t.Fatalf("record %+v, want %+v", r, want)
	}
	switch {
	case r.Kind == kindAdmitted && (want.status == http.StatusOK && want.stage == stageLog || want.reason == "log_timeout"):
		if want.status == http.StatusOK {
			left[0].stage = stageHandler
		}
	case r.Kind == kindHandled && want.stage == stageHandler && r.Status == http.StatusOK:
		m.records[r.RequestID] = left[1:]
	case r.Kind == kindRejected && r.Status == want.status && r.Stage == want.stage && r.Error == want.code && (want.reason == "" || r.Reason == want.reason):
		m.records[r.RequestID] = left[1:]
	default:
		t.Fatalf("record %+v, want %+v", r, want)
	}
}

// replacement is one list that was put in force; a client that left can leave
// it without a record.
type replacement struct {
	sum  string
	sure bool // its record must exist
}

// recordedAll reports whether sums are the records of want in order, with
// none missing that must exist.
func recordedAll(want []replacement, sums []string) bool {
	if len(want) == 0 {
		return len(sums) == 0
	}
	if len(sums) > 0 && sums[0] == want[0].sum && recordedAll(want[1:], sums[1:]) {
		return true
	}
	return !want[0].sure && recordedAll(want[1:], sums)
}
