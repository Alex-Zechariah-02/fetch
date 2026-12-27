// Logs that versions without a schema wrote, frozen in testdata/unversioned as
// their writer left them. The readers of today must go on reading them: no later
// version can write such a file again.

package guard

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// frozen is the SHA-256 of each file.
func frozen() map[string]string {
	return map[string]string{
		"events/archive/orders-security-2026-12-26T17-12-43.853.log.gz": "67d46161f14b46b25a3533d0e7da55ced282f6fbae30818b1e31dc174a6102a8",
		"events/orders-security.log":                                    "53b98174190eae02e127e6d91baa119da45a7de9f43f7c534f53a829efe33bb0",
		"receipt/orders-security.log":                                   "073618fc68eeb8cc8b06a2adfb1089f1bb09cbf175a19d0c6c3f0fe4177cc418",
		"receipt/receipts.json":                                         "cff1e0726936bf8a0359887b39c8923a162c990f3c81bef90d81ac6757399d04",
		"storage_space/orders-security.log":                             "bd6a3ffaf591b1382afe913a3b8af8c53296a0abb4bb5bc0002838782911ec19",
		"sync_failed/orders-security-2026-12-26T17-12-42.523.log":       "546098cd7d6d96ae9d45e4ee328317c627b8b315aba458330e59031a38278f4e",
		"sync_failed/orders-security.log":                               "4ce77a529a83f7593dea69541ed3a0d1809f66232766e7b63f496c7510e198d3",
		"sync_failed_start/orders-security-2026-12-26T17-12-42.529.log": "2da7a257bbc6eb0a0af188a8654b6fd91aacf3d6598c35a98cef494acf4d02b0",
		"sync_failed_start/orders-security.log":                         "e7843092e31caee1a28a0aadbb9c57b11357e2a780f70e9bab274a18bc22bbd2",
		"torn/orders-security.log":                                      "c59a18bda84320576bf7a1cf7a0af73ac2857eb987a5d002974ba1aed22344ca",
	}
}

// thaw copies the frozen log of the case name to a new folder.
func thaw(t *testing.T, name string) string {
	t.Helper()
	dir, want := t.TempDir(), frozen()
	maps.DeleteFunc(want, func(path, _ string) bool { return !strings.HasPrefix(path, name+"/") })
	source := os.DirFS(filepath.Join("testdata", "unversioned"))
	err := fs.WalkDir(source, name, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(source, path)
		if err != nil {
			return err
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != want[path] {
			t.Errorf("%s has other bytes than its writer wrote: SHA-256 %x", path, sum)
		}
		delete(want, path)
		target := filepath.Join(dir, strings.TrimPrefix(path, name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(want) > 0 {
		t.Errorf("files missing: %v", want)
	}
	return dir
}

// decoded reads the whole lines of data, and at holds where each one starts. The
// rest is what follows the last line end.
func decoded(t *testing.T, data []byte) (lines []record, at []int64, rest string) {
	t.Helper()
	start := int64(0)
	for line := range bytes.Lines(data) {
		if !bytes.HasSuffix(line, []byte("\n")) {
			return lines, at, string(line)
		}
		var r record
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		lines, at = append(lines, r), append(at, start)
		start += int64(len(line))
	}
	return lines, at, ""
}

func kindsOf(lines []record) []kind {
	var kinds []kind
	for _, r := range lines {
		kinds = append(kinds, r.Kind)
	}
	return kinds
}

// described checks what describe or header said of a file against its records.
func described(t *testing.T, got record, data []byte) {
	t.Helper()
	lines, _, _ := decoded(t, data)
	sum := sha256.Sum256(data)
	if got.Bytes != int64(len(data)) || got.Digest != hex.EncodeToString(sum[:]) || !got.First.Equal(lines[0].Time) || !got.Last.Equal(lines[len(lines)-1].Time) {
		t.Errorf("a file of %d bytes, SHA-256 %x, with records from %v to %v is described as %+v", len(data), sum, lines[0].Time, lines[len(lines)-1].Time, got)
	}
}

func TestUnversionedLogStaysReadable(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		active  []kind
		torn    bool
		rotated []kind // of the one rotated file, plain or compressed
	}{
		"events":            {active: []kind{kindHandled, kindArchived, kindEvicted, kindAdmitted, kindHandled, kindRejected, kindBlocked}, rotated: []kind{kindHandled, kindArchived, kindAdmitted, kindHandled, kindAdmitted, kindHandled, kindAdmitted, kindHandled, kindAdmitted}},
		"torn":              {active: []kind{kindAdmitted, kindHandled}, torn: true},
		"sync_failed":       {active: []kind{kindRecovered, kindAdmitted, kindHandled}, rotated: []kind{kindAdmitted, kindHandled, kindAdmitted}},
		"sync_failed_start": {active: []kind{kindRecovered, kindAdmitted, kindHandled}, rotated: []kind{kindAdmitted}},
		"storage_space":     {active: []kind{kindAdmitted, kindHandled, kindRecovered, kindAdmitted, kindHandled}},
		"receipt":           {active: []kind{kindAdmitted}},
	} {
		// A crash on Linux also leaves the zero bytes that were filled ahead.
		for tail, zeros := range map[string]int{"": 0, " with a zero tail": 4096} {
			t.Run(name+tail, func(t *testing.T) {
				t.Parallel()
				dir := thaw(t, name)
				path := filepath.Join(dir, LogFile("orders"))
				old := readText(t, path)
				if err := os.WriteFile(path, append([]byte(old), make([]byte, zeros)...), 0o600); err != nil {
					t.Fatal(err)
				}
				lines, _, rest := decoded(t, []byte(old))
				if got := kindsOf(lines); !slices.Equal(got, tc.active) || (rest != "") != tc.torn {
					t.Errorf("the active file has %q and ends with %q, want %q and a cut record %t", got, rest, tc.active, tc.torn)
				}
				got, err := describe(t.Context(), path)
				if err != nil {
					t.Fatal(err)
				}
				described(t, got, []byte(old))
				checkRotated(t, dir, tc.rotated)

				// The unversioned writer appends after what is there without altering it.
				// The schema 1 writer seals and rotates a nonempty legacy file instead,
				// and adds production recovery-reader checks for these fixtures.
				l, err := openLog(t.Context(), path, logSettings(Storage{}))
				if err != nil {
					t.Fatal(err)
				}
				admitErr := admit(l, "GET")
				l.close()
				if admitErr != nil || l.result() != nil {
					t.Fatalf("admission %v, close %v", admitErr, l.result())
				}
				if tc.torn {
					old += "\n"
				}
				added, kept := strings.CutPrefix(readText(t, path), old)
				if next, _, rest := decoded(t, []byte(added)); !kept || rest != "" || !slices.Equal(kindsOf(next), []kind{kindAdmitted}) {
					t.Errorf("the old records are kept %t and %q follows them, want one admission", kept, added)
				}
			})
		}
	}
}

// checkRotated checks the one rotated file of the log in dir, or that it has none
// when want is empty.
func checkRotated(t *testing.T, dir string, want []kind) {
	t.Helper()
	files, err := rotatedFiles(t.Context(), filepath.Join(dir, LogFile("orders")), filepath.Join(dir, "archive"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != min(len(want), 1) {
		t.Fatalf("the rotated files are %+v, want one: %t", files, len(want) > 0)
	}
	for _, f := range files {
		read := func(path string) (record, error) { return describe(t.Context(), path) }
		data := []byte(readText(t, f.Path()))
		if f.Packed {
			read = header
			zr, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if data, err = io.ReadAll(zr); err != nil {
				t.Fatal(err)
			}
		}
		got, err := read(f.Path())
		if err != nil {
			t.Fatal(err)
		}
		described(t, got, data)
		if lines, _, _ := decoded(t, data); !slices.Equal(kindsOf(lines), want) {
			t.Errorf("%s has %q, want %q", f.Name, kindsOf(lines), want)
		}
	}
}

// The receipt of an archived file describes the compressed file that is there.
func TestUnversionedReceiptNamesItsFile(t *testing.T) {
	t.Parallel()
	dir := thaw(t, "events")
	lines, _, _ := decoded(t, []byte(readText(t, filepath.Join(dir, LogFile("orders")))))
	receipt := lines[slices.IndexFunc(lines, func(r record) bool { return r.Kind == kindArchived })]
	path := filepath.Join(dir, "archive", receipt.File+securitylog.PackedSuffix)
	got, err := header(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != receipt.Digest || got.Bytes != receipt.Bytes || !got.First.Equal(receipt.First) || !got.Last.Equal(receipt.Last) || int64(len(readText(t, path))) != receipt.Archived {
		t.Errorf("the receipt %+v names a file described as %+v", receipt, got)
	}
}

// A recovery after a failed sync names the first byte that no sync confirmed: the
// admission of request 2 starts there. After a full disk it names no file.
func TestUnversionedRecoveryNamesTheFailedRecords(t *testing.T) {
	t.Parallel()
	const failed = "00000000000000000000000000000002"
	for name, reason := range map[string]string{"sync_failed": "sync_failed", "sync_failed_start": "sync_failed", "storage_space": "storage_space"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := thaw(t, name)
			lines, _, _ := decoded(t, []byte(readText(t, filepath.Join(dir, LogFile("orders")))))
			got := lines[slices.IndexFunc(lines, func(r record) bool { return r.Kind == kindRecovered })]
			if got.Reason != reason || got.Lost != 1 {
				t.Errorf("the recovery has the reason %q and %d lost records, want %q and 1", got.Reason, got.Lost, reason)
			}
			if reason == "storage_space" {
				if got.File != "" || got.Offset != 0 {
					t.Errorf("the recovery names %q from %d", got.File, got.Offset)
				}
				return
			}
			old, at, _ := decoded(t, []byte(readText(t, filepath.Join(dir, got.File))))
			first := slices.IndexFunc(old, func(r record) bool { return r.RequestID == failed })
			if first < 0 || at[first] != got.Offset {
				t.Errorf("the recovery names byte %d of %s, whose records start at %v, want the one of request %s", got.Offset, got.File, at, failed)
			}
		})
	}
}

// Orders has a receipt of a request whose final record is in no file.
func TestUnversionedLogLacksTheFinalRecord(t *testing.T) {
	t.Parallel()
	dir := thaw(t, "receipt")
	var orders struct {
		Receipts []struct {
			RequestID string `json:"request_id"`
			Status    int
		}
	}
	if err := json.Unmarshal([]byte(readText(t, filepath.Join(dir, "receipts.json"))), &orders); err != nil {
		t.Fatal(err)
	}
	lines, _, _ := decoded(t, []byte(readText(t, filepath.Join(dir, LogFile("orders")))))
	if len(orders.Receipts) != 1 || orders.Receipts[0].Status != http.StatusCreated || len(lines) != 1 || lines[0].Kind != kindAdmitted || lines[0].RequestID != orders.Receipts[0].RequestID {
		t.Errorf("Orders has the receipts %+v and the log %+v, want one order and its admission alone", orders.Receipts, lines)
	}
}
