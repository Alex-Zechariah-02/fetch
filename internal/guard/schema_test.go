// A start on a log that a later version went on in: it is refused and no log file
// changes. Only the newest readable record decides.

package guard

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

const (
	// versioned is a batch of guard schema 1 as a later version writes it.
	versioned = `{"schema":1,"run":"00112233445566778899aabbccddeeff","seq":1,"time":"2027-01-01T00:00:00Z","kind":"request.admitted","request_id":"00000000000000000000000000000001","method":"GET","path":"/orders"}
{"schema":1,"run":"00112233445566778899aabbccddeeff","seq":2,"time":"2027-01-01T00:00:00Z","kind":"log.batch","batch":1,"records":1,"first_seq":1,"offset":0,"sha256":"5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03"}
`
	unversioned = `{"seq":1,"time":"2026-01-01T00:00:00Z","kind":"request.admitted","path":"/orders"}
`
	olderFile = "orders-security-2027-01-01T00-00-00.000.log"
	newerFile = "orders-security-2027-01-02T00-00-00.000.log"
	// torn starts a record that a crash cut.
	torn = `{"schema":1,"run":"0011`
)

// packedText is text as one gzip member.
func packedText(t *testing.T, text string) string {
	t.Helper()
	var out bytes.Buffer
	zw := gzip.NewWriter(&out)
	if _, err := zw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// planted writes files below a new folder, each dated in the past, so a later write
// shows in its time.
func planted(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	then := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, then, then); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type content struct {
	text string
	mode fs.FileMode
	at   time.Time
}

// folderState holds every file below dir except the lock.
func folderState(t *testing.T, dir string) map[string]content {
	t.Helper()
	state := map[string]content{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.HasSuffix(path, ".lock") {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		state[path] = content{string(data), info.Mode(), info.ModTime()}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestLaterSchemaStopsTheStart(t *testing.T) {
	t.Parallel()
	active := LogFile("orders")
	zeros := strings.Repeat("\x00", 4096)
	// More records than the window that is searched, and than its buffer.
	long := strings.Repeat(unversioned, 3*schemaWindow/len(unversioned))
	// The last record goes on past the first filling of that buffer.
	split := long[:2*schemaWindow+40-len(versioned)] + "\n" + versioned
	damaged := strings.Repeat("x", 3*schemaWindow)
	for name, tc := range map[string]struct {
		files map[string]string
		in    string // the file that is named
	}{
		"active file":                       {map[string]string{active: versioned}, active},
		"active file after older records":   {map[string]string{active: unversioned + versioned}, active},
		"active file before a cut record":   {map[string]string{active: versioned + torn}, active},
		"active file before a zero tail":    {map[string]string{active: versioned + zeros}, active},
		"cut record and a zero tail":        {map[string]string{active: versioned + torn + zeros}, active},
		"record without its line end":       {map[string]string{active: strings.TrimSuffix(versioned, "\n")}, active},
		"long active file":                  {map[string]string{active: long + versioned}, active},
		"rotated file beside an empty one":  {map[string]string{active: "", olderFile: unversioned, newerFile: versioned}, newerFile},
		"rotated file beside a cut record":  {map[string]string{active: torn, newerFile: versioned}, newerFile},
		"rotated file beside a zero tail":   {map[string]string{active: zeros, newerFile: versioned}, newerFile},
		"rotated file without an active":    {map[string]string{newerFile: versioned}, newerFile},
		"compressed file in the log folder": {map[string]string{active: "", newerFile + ".gz": packedText(t, versioned)}, newerFile + ".gz"},
		"plain file in the archive":         {map[string]string{active: "", olderFile: unversioned, "archive/" + newerFile: versioned}, "archive/" + newerFile},
		"compressed file in the archive":    {map[string]string{olderFile: unversioned, "archive/" + newerFile + ".gz": packedText(t, versioned)}, "archive/" + newerFile + ".gz"},
		"long compressed file":              {map[string]string{"archive/" + newerFile + ".gz": packedText(t, long+versioned)}, "archive/" + newerFile + ".gz"},
		"record across the buffer's end":    {map[string]string{"archive/" + newerFile + ".gz": packedText(t, split)}, "archive/" + newerFile + ".gz"},
		"active file with a damaged end":    {map[string]string{active: versioned + damaged}, active},
		"compressed file, damaged end":      {map[string]string{newerFile + ".gz": packedText(t, versioned+damaged)}, newerFile + ".gz"},
		"file before one without a record":  {map[string]string{olderFile: versioned, newerFile: torn}, olderFile},
		"compressed form of a plain file":   {map[string]string{active: "", newerFile: unversioned, newerFile + ".gz": packedText(t, versioned)}, newerFile + ".gz"},
		"plain form of a compressed file":   {map[string]string{active: "", newerFile: versioned, newerFile + ".gz": packedText(t, unversioned)}, newerFile},
		"archived form of a live file":      {map[string]string{newerFile: unversioned, "archive/" + newerFile: versioned}, "archive/" + newerFile},
		"damaged compressed file":           {map[string]string{"archive/" + newerFile + ".gz": packedText(t, versioned)[:len(packedText(t, versioned))-4]}, "archive/" + newerFile + ".gz"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := planted(t, tc.files)
			before := folderState(t, dir)
			l, err := openStored(t.Context(), filepath.Join(dir, active), Storage{}.withDefaults(dir))
			if err == nil {
				l.close()
			}
			var refused *schemaError
			if !errors.As(err, &refused) {
				t.Fatalf("the start returned %v, want a refusal of the schema", err)
			}
			// The log resolves links in its folder's path, so the names are compared.
			if refused.schema != "1" || !strings.HasSuffix(filepath.ToSlash(refused.path), "/"+tc.in) {
				t.Errorf("refused %s for schema %s, want %s for schema 1", refused.path, refused.schema, tc.in)
			}
			if after := folderState(t, dir); !maps.Equal(before, after) {
				t.Errorf("the refused start left %d files, some changed, want the %d of before unchanged", len(after), len(before))
			}
			owner, err := securitylog.Own(filepath.Join(dir, active))
			if err != nil {
				t.Fatalf("the refused start keeps the lock: %v", err)
			}
			if err := owner.Close(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestOlderSchemaLetsTheStartGoOn(t *testing.T) {
	t.Parallel()
	active := LogFile("orders")
	for name, files := range map[string]map[string]string{
		"newest record without a schema":       {active: versioned + unversioned},
		"schema in an older rotated file":      {active: "", olderFile: versioned, newerFile: unversioned},
		"schema in a file before the active":   {active: unversioned, newerFile: versioned},
		"no readable record":                   {active: "null\n[1]\nno record\n" + torn},
		"newest rotated file is no gzip file":  {newerFile + ".gz": "not gzip"},
		"a file at the archive folder's place": {"archive": "no folder"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := planted(t, files)
			storage := Storage{MinFree: 1}.withDefaults(dir)
			l, err := openStored(t.Context(), filepath.Join(dir, active), storage)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(l.close)
			if err := admit(l, "GET"); err != nil {
				t.Error(err)
			}
		})
	}
}

// A start whose context ended while it read a compressed file has read no schema.
func TestSchemaCheckEndsWithItsContext(t *testing.T) {
	t.Parallel()
	active := LogFile("orders")
	dir := planted(t, map[string]string{newerFile + ".gz": packedText(t, unversioned)})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := checkSchema(ctx, filepath.Join(dir, active), ""); !errors.Is(err, context.Canceled) {
		t.Errorf("the check returned %v, want the end of its context", err)
	}
}

func TestUnlistedArchiveLetsTheStartGoOn(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Every system refuses this folder name, and none says that the folder is missing.
	storage := Storage{Archive: filepath.Join(dir, "archive\x00"), MinFree: 1}.withDefaults(dir)
	l, err := openStored(t.Context(), filepath.Join(dir, LogFile("orders")), storage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	if err := admit(l, "GET"); err != nil {
		t.Error(err)
	}
}

func TestSchemaRefusalNamesFileAndSchema(t *testing.T) {
	t.Parallel()
	const want = "security log /logs/orders-security.log has schema 1, which this version cannot continue"
	if got := (&schemaError{path: "/logs/orders-security.log", schema: "1"}).Error(); got != want {
		t.Errorf("the refusal says %q, want %q", got, want)
	}
}
