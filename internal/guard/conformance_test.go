// The shared log conformance cases (securitylog/securitylogtest) run
// against this log's rotated names, file listing order and packed headers;
// the gateway's audit log runs the same cases and must agree on every case.

package guard

import (
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
	"github.com/Alex-Zechariah-02/apiward/securitylog/securitylogtest"
)

// RotatedName writes each shared name, rotatedFiles reads each shared name
// back from a real folder, and the listing order keeps earlier-version
// numbers in the Fetch order (.1 newest).
func TestConformanceRotatedNames(t *testing.T) {
	t.Parallel()
	for _, tc := range securitylogtest.Names() {
		if name := securitylog.RotatedName(securitylogtest.Active, tc.At); name != tc.Name {
			t.Errorf("rotatedName(%q, %s) = %q, want %q", securitylogtest.Active, tc.At, name, tc.Name)
		}
	}
	parsed := t.TempDir()
	want := map[string]securitylogtest.Parsed{}
	for _, tc := range securitylogtest.ParsedNames() {
		if tc.Rotated {
			plain := strings.TrimSuffix(tc.Name, securitylog.PackedSuffix)
			if kept, ok := want[plain]; !ok || kept.Packed {
				want[plain] = tc
			}
		}
		if runtime.GOOS == "windows" && strings.Contains(tc.Name, ":") {
			t.Logf("%q is not a Windows file name", tc.Name)
			continue
		}
		if err := os.WriteFile(filepath.Join(parsed, tc.Name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := rotatedFiles(t.Context(), filepath.Join(parsed, securitylogtest.Active), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != len(want) {
		t.Errorf("%d rotated files listed, want %d", len(listed), len(want))
	}
	for _, f := range listed {
		tc := want[f.Plain()]
		if f.Name != tc.Name || f.Packed != tc.Packed || f.Number != tc.Number || !f.Rotated.Equal(tc.Time) {
			t.Errorf("%s listed as {Packed:%v Number:%d Rotated:%s}, want %s {Packed:%v Number:%d Rotated:%s}",
				f.Name, f.Packed, f.Number, f.Rotated, tc.Name, tc.Packed, tc.Number, tc.Time)
		}
	}
	dir := t.TempDir()
	for _, name := range securitylogtest.Listed().Files {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	files, err := rotatedFiles(t.Context(), filepath.Join(dir, securitylogtest.Active), "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if want := securitylogtest.Listed().HighFirst; !slices.Equal(names, want) {
		t.Errorf("rotated files listed %v, want %v", names, want)
	}
}

// pack writes the listed name and description into the gzip header, and
// header accepts or refuses each listed comment as the gateway's reader does.
func TestConformancePackHeader(t *testing.T) {
	t.Parallel()
	for _, packed := range []securitylogtest.Pack{securitylogtest.Packed(), securitylogtest.Padded()} {
		dir := t.TempDir()
		src := filepath.Join(dir, packed.Name)
		if err := os.WriteFile(src, []byte(packed.Content), 0o600); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(dir, "archive")
		if err := os.Mkdir(archive, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := pack(t.Context(), src, archive, 1<<30); err != nil {
			t.Fatal(err)
		}
		gz, err := os.Open(filepath.Join(archive, packed.Name+securitylog.PackedSuffix))
		if err != nil {
			t.Fatal(err)
		}
		zr, err := gzip.NewReader(gz)
		if err != nil {
			t.Fatal(err)
		}
		if zr.Name != packed.Name || zr.Comment != packed.Comment {
			t.Errorf("packed header = {%q %q}, want {%q %q}", zr.Name, zr.Comment, packed.Name, packed.Comment)
		}
		body, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != securitylogtest.Packed().Content {
			t.Errorf("unpacked content = %q, want the pack case's %q", body, securitylogtest.Packed().Content)
		}
		if err := errors.Join(zr.Close(), gz.Close()); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	for i, tc := range securitylogtest.Headers() {
		path := filepath.Join(dir, "header-case.gz")
		out, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		zw := gzip.NewWriter(out)
		zw.Comment = tc.Comment
		if _, err := zw.Write([]byte("{}\n")); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(zw.Close(), out.Close()); err != nil {
			t.Fatal(err)
		}
		r, err := header(path)
		if !tc.Accepted {
			if err == nil {
				t.Errorf("case %d (%s): header accepted, want refusal", i, tc.Why)
			}
			continue
		}
		if err != nil {
			t.Errorf("case %d: header(%q) refused: %v", i, tc.Comment, err)
			continue
		}
		if !r.First.Equal(tc.First) || !r.Last.Equal(tc.Last) || r.Digest != tc.SHA256 || r.Bytes != tc.Bytes {
			t.Errorf("case %d: header = {%s %s %s %d}, want {%s %s %s %d}",
				i, r.First, r.Last, r.Digest, r.Bytes, tc.First, tc.Last, tc.SHA256, tc.Bytes)
		}
	}
}
