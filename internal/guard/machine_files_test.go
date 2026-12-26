// Reading a security log's folders back for the state tests: every file of the
// log in each folder, plain or packed, with its records in file order.

package guard

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"pgregory.net/rapid"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// tornLine is the part of a record that a simulated crash leaves at the end
// of the active file; the log ends its line and keeps it.
const tornLine = `{"seq":7,"ti`

// logFile is one file of a log as a reader sees it.
type logFile struct {
	plain  string // the name without ".gz"
	packed bool
	stored int64 // bytes on disk
	size   int64 // bytes of records
	lines  []string
}

// readLogFile reads one file; a zero tail is no part of its records.
func readLogFile(path string) (f logFile, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return logFile{}, err
	}
	name := filepath.Base(path)
	f.stored = int64(len(data))
	f.plain, f.packed = strings.CutSuffix(name, securitylog.PackedSuffix)
	if f.packed {
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return logFile{}, fmt.Errorf("%s: %w", name, err)
		}
		if data, err = io.ReadAll(zr); err != nil {
			return logFile{}, fmt.Errorf("%s: %w", name, err)
		}
	}
	data = bytes.TrimRight(data, "\x00")
	f.size = int64(len(data))
	for line := range strings.Lines(string(data)) {
		if strings.TrimSpace(line) != tornLine {
			f.lines = append(f.lines, line)
		}
	}
	return f, nil
}

// readLogFolder reads the log's files in dir by their documented names; a
// missing folder, or a file in its place, holds none.
func readLogFolder(dir, api string) ([]logFile, error) {
	entries, err := os.ReadDir(dir)
	if info, statErr := os.Stat(dir); errors.Is(statErr, fs.ErrNotExist) || statErr == nil && !info.IsDir() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []logFile
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, api+"-security") || !strings.HasSuffix(strings.TrimSuffix(name, securitylog.PackedSuffix), ".log") {
			continue
		}
		f, err := readLogFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

// decodeLine reads one record line whole.
func decodeLine(line string) (record, error) {
	var r record
	if !strings.HasSuffix(line, "\n") {
		return r, fmt.Errorf("record without a line end: %q", line)
	}
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		return r, fmt.Errorf("record %q: %w", line, err)
	}
	return r, nil
}

// noPartialFiles checks that a pass left no half-made file in dir.
func noPartialFiles(t *rapid.T, dir string) {
	partial, err := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(partial) > 0 {
		t.Fatalf("temporary files left: %v", partial)
	}
}

func rename(t *rapid.T, from, to string) {
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}
