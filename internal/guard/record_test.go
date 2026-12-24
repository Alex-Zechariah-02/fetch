// The stored line of every record kind, pinned byte for byte. A member
// renamed or retagged in record.go changes appendRecord's output and fails
// here, instead of silently breaking every reader of the log's old files.

package guard

import (
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestStoredLinesKeepTheirFormat(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2026, time.December, 24, 10, 30, 0, 0, time.UTC)
	first := time.Date(2026, time.December, 24, 10, 0, 0, 0, time.UTC)
	last := time.Date(2026, time.December, 24, 10, 29, 59, 0, time.UTC)
	rows := []struct {
		r    record
		line string
	}{
		{r: record{Seq: 1, Time: stamp, Kind: kindRejected, RequestID: "req-1", API: "orders", Stage: stageRBAC, Decision: decisionReject, Status: http.StatusForbidden, Error: "forbidden", Reason: "no_permit", Method: "GET", Path: "/orders", Operation: "list-orders", Subject: "cust-1", Roles: []string{"reader"}, IgnoredRoles: []string{"admin"}, Client: "192.0.2.1", DurationMS: 1.5},
			line: `{"seq":1,"time":"2026-12-24T10:30:00Z","kind":"request.rejected","request_id":"req-1","api":"orders","stage":"rbac","decision":"reject","status":403,"error":"forbidden","reason":"no_permit","method":"GET","path":"/orders","operation":"list-orders","subject":"cust-1","roles":["reader"],"ignored_roles":["admin"],"client_address":"192.0.2.1","duration_ms":1.5}`},
		{r: record{Seq: 2, Time: stamp, Kind: kindAdmitted, RequestID: "req-2", API: "orders", Stage: stageLog, Decision: decisionAdmit, Method: "POST", Path: "/orders", Operation: "create-order", Subject: "cust-2", Roles: []string{"writer"}, Client: "192.0.2.2"},
			line: `{"seq":2,"time":"2026-12-24T10:30:00Z","kind":"request.admitted","request_id":"req-2","api":"orders","stage":"log","decision":"admit","method":"POST","path":"/orders","operation":"create-order","subject":"cust-2","roles":["writer"],"client_address":"192.0.2.2"}`},
		{r: record{Seq: 3, Time: stamp, Kind: kindHandled, RequestID: "req-3", API: "orders", Stage: stageHandler, Decision: decisionHandled, Status: http.StatusOK, Method: "GET", Path: "/orders/1", Operation: "get-order", Subject: "cust-3", Roles: []string{"reader"}, Client: "192.0.2.3", DurationMS: 2.5},
			line: `{"seq":3,"time":"2026-12-24T10:30:00Z","kind":"request.handled","request_id":"req-3","api":"orders","stage":"handler","decision":"handled","status":200,"method":"GET","path":"/orders/1","operation":"get-order","subject":"cust-3","roles":["reader"],"client_address":"192.0.2.3","duration_ms":2.5}`},
		{r: record{Seq: 4, Time: stamp, Kind: kindSummary, API: "orders", First: first, Counts: map[string]uint64{"ingress": 3, "path_not_canonical": 1}, Addresses: []addressCount{{Address: "192.0.2.9", Count: 3}, {Address: "198.51.100.4", Count: 1}}},
			line: `{"seq":4,"time":"2026-12-24T10:30:00Z","kind":"audit.ingress_summary","api":"orders","first":"2026-12-24T10:00:00Z","counts":{"ingress":3,"path_not_canonical":1},"addresses":[{"address":"192.0.2.9","count":3},{"address":"198.51.100.4","count":1}]}`},
		{r: record{Seq: 5, Time: stamp, Kind: kindLoss, Lost: 7},
			line: `{"seq":5,"time":"2026-12-24T10:30:00Z","kind":"log.loss","lost":7}`},
		{r: record{Seq: 6, Time: stamp, Kind: kindBlocked, API: "orders", Accounts: 12},
			line: `{"seq":6,"time":"2026-12-24T10:30:00Z","kind":"blocked.replaced","api":"orders","accounts":12}`},
		{r: record{Seq: 7, Time: stamp, Kind: kindEvicted, API: "orders", Reason: "disk_pressure", First: first, File: "orders-security-2026-12-24T10-00-00Z.log", Bytes: 4096, Digest: "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", Last: last, Target: targetLive},
			line: `{"seq":7,"time":"2026-12-24T10:30:00Z","kind":"log.evicted","api":"orders","reason":"disk_pressure","first":"2026-12-24T10:00:00Z","file":"orders-security-2026-12-24T10-00-00Z.log","bytes":4096,"sha256":"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08","last":"2026-12-24T10:29:59Z","target":"live"}`},
		{r: record{Seq: 8, Time: stamp, Kind: kindArchived, API: "orders", First: first, File: "orders-security-2026-12-24T09-00-00Z.log", Bytes: 8192, Digest: "b5bb9d8014a0f9b1d61e21e796d78dccdf1352f23cd32812f4850b878ae4944c", Last: last, Archived: 2048, Target: targetArchive},
			line: `{"seq":8,"time":"2026-12-24T10:30:00Z","kind":"log.archived","api":"orders","first":"2026-12-24T10:00:00Z","file":"orders-security-2026-12-24T09-00-00Z.log","bytes":8192,"sha256":"b5bb9d8014a0f9b1d61e21e796d78dccdf1352f23cd32812f4850b878ae4944c","last":"2026-12-24T10:29:59Z","archived_bytes":2048,"target":"archive"}`},
		{r: record{Seq: 9, Time: stamp, Kind: kindRecovered, Reason: "sync_failed", DurationMS: 250.5, Lost: 3, File: "orders-security.log", Offset: 8192},
			line: `{"seq":9,"time":"2026-12-24T10:30:00Z","kind":"log.recovered","reason":"sync_failed","duration_ms":250.5,"lost":3,"file":"orders-security.log","offset":8192}`},
	}
	for _, tc := range rows {
		t.Run(string(tc.r.Kind), func(t *testing.T) {
			if got := string(appendRecord(nil, &tc.r)); got != tc.line+"\n" {
				t.Fatalf("stored line:\n got %s\nwant %s\n", got, tc.line)
			}
		})
	}
	fields := reflect.TypeFor[record]()
	for i := range fields.NumField() {
		name := fields.Field(i).Name
		set := false
		for _, tc := range rows {
			if !reflect.ValueOf(tc.r).Field(i).IsZero() {
				set = true
				break
			}
		}
		if !set {
			t.Errorf("no stored line gives %s a value", name)
		}
	}
}
