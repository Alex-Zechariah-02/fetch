// Rule-table bounds and bounded file reads: exact minimum count and window
// pass, any invalid bound is refused, and readFile reads up to exactly limit
// bytes while refusing one byte more.
// The shared limits (securitylogtest) keep this log's constants equal to the
// gateway's.

package guard

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog/securitylogtest"
)

func TestRuleTableAndFileSizeLimits(t *testing.T) {
	// Exact lower bounds (Count=1, Window=1ms, leading '/') are accepted.
	if _, err := newTable([]Operation{
		{ID: "min", API: "orders", Method: http.MethodGet, Target: "/ok", Count: 1, Window: time.Millisecond},
	}); err != nil {
		t.Fatalf("valid rule at lower bounds refused: %v", err)
	}
	for _, tc := range []struct {
		name string
		op   Operation
	}{
		{"zero count", Operation{ID: "count", API: "orders", Method: http.MethodGet, Target: "/ok", Count: 0, Window: time.Second}},
		{"sub-ms window", Operation{ID: "window", API: "orders", Method: http.MethodGet, Target: "/ok", Count: 1, Window: time.Millisecond - 1}},
		{"missing slash", Operation{ID: "target", API: "orders", Method: http.MethodGet, Target: "ok", Count: 1, Window: time.Second}},
	} {
		_, err := newTable([]Operation{tc.op})
		var invalid ruleError
		if !errors.As(err, &invalid) || invalid.id != tc.op.ID {
			t.Errorf("%s: newTable error %v, want a refusal naming %q", tc.name, err, tc.op.ID)
		}
	}

	dir := t.TempDir()
	exactPath := filepath.Join(dir, "exact.dat")
	exactBytes := bytes.Repeat([]byte("a"), maxFile)
	if err := os.WriteFile(exactPath, exactBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readFile(exactPath, maxFile)
	if err != nil {
		t.Fatalf("file at exact %d-byte limit refused: %v", maxFile, err)
	}
	if len(got) != maxFile {
		t.Fatalf("readFile returned %d bytes for %d-byte file, want %d", len(got), maxFile, maxFile)
	}

	overPath := filepath.Join(dir, "over.dat")
	if err := os.WriteFile(overPath, bytes.Repeat([]byte("a"), maxFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readFile(overPath, maxFile); err == nil {
		t.Fatalf("file of %d bytes accepted under %d-byte limit", maxFile+1, maxFile)
	}
}

func TestSharedLimits(t *testing.T) {
	t.Parallel()
	shared := securitylogtest.Shared()
	if maxLogBytes != shared.FileBytes {
		t.Errorf("maxLogBytes = %d, want %d", maxLogBytes, shared.FileBytes)
	}
	if logFiles != shared.Files {
		t.Errorf("logFiles = %d, want %d", logFiles, shared.Files)
	}
	if maxInFlight != shared.InFlight {
		t.Errorf("maxInFlight = %d, want %d", maxInFlight, shared.InFlight)
	}
	if queueSize != shared.Queue {
		t.Errorf("queueSize = %d, want %d", queueSize, shared.Queue)
	}
	if noteRoom != shared.Notes {
		t.Errorf("noteRoom = %d, want %d", noteRoom, shared.Notes)
	}
	if commitWait != shared.Wait {
		t.Errorf("commitWait = %s, want %s", commitWait, shared.Wait)
	}
	if defaultMinFree != shared.MinFree {
		t.Errorf("defaultMinFree = %d, want %d", defaultMinFree, shared.MinFree)
	}
	if defaultReserve != shared.Reserve {
		t.Errorf("defaultReserve = %d, want %d", defaultReserve, shared.Reserve)
	}
	if archiveCheck != shared.Period {
		t.Errorf("archiveCheck = %s, want %s", archiveCheck, shared.Period)
	}
	if retryEvery != shared.Retry {
		t.Errorf("retryEvery = %s, want %s", retryEvery, shared.Retry)
	}
	if defaultReservePause != shared.Pause {
		t.Errorf("defaultReservePause = %s, want %s", defaultReservePause, shared.Pause)
	}
	// Five APIs share the bound of the gateway.
	if 5*DefaultArchiveBytes != shared.ArchiveBytes {
		t.Errorf("5 * DefaultArchiveBytes = %d, want %d", 5*DefaultArchiveBytes, shared.ArchiveBytes)
	}
}
