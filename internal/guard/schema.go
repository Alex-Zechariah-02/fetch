// The check before a start changes anything in the log. This version writes
// records without a schema, so a newest record that names one was written by a
// later version, whose files this one cannot continue: the start is refused.
// The active file decides, or the newest rotated file with a readable record when
// it is missing or holds none. Only a part of a file is kept in memory.

package guard

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// schemaWindow is how much of a file's end is searched first for a readable
// record: hundreds of ordinary records, so few files are read any further.
const schemaWindow = 1 << 20

// schemaError refuses the log file at path, whose newest record names schema.
type schemaError struct{ path, schema string }

func (e *schemaError) Error() string {
	return fmt.Sprintf("security log %s has schema %s, which this version cannot continue", e.path, e.schema)
}

// checkSchema refuses the log at active with a schemaError when its newest
// readable record names a schema. It changes no file. A file that the system
// cannot read is an error, since nothing shows that this version can go on.
func checkSchema(ctx context.Context, active, archive string) error {
	info, err := os.Lstat(active)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return nil // the open refuses it
	default:
		found, err := judge(ctx, securitylog.File{Dir: filepath.Dir(active), Name: filepath.Base(active)})
		if found || err != nil {
			return err
		}
	}
	files, err := securitylog.Scan(filepath.Dir(active), active)
	if err != nil {
		return err
	}
	files = append(files, reachable(active, archive)...)
	slices.SortStableFunc(files, func(a, b securitylog.File) int { return securitylog.HighFirst.Compare(b, a) })
	for len(files) > 0 {
		// Each form of a rotated file counts: one can hold a record that another does not.
		forms := 1
		for forms < len(files) && securitylog.HighFirst.Compare(files[0], files[forms]) == 0 {
			forms++
		}
		decided := false
		for _, f := range files[:forms] {
			found, err := judge(ctx, f)
			if err != nil {
				return err
			}
			decided = decided || found
		}
		if decided {
			return nil
		}
		files = files[forms:]
	}
	return nil
}

// reachable lists the archived files of active, none for an archive that cannot be
// listed: a log starts without its archive, and the archiver then names the cause.
func reachable(active, archive string) []securitylog.File {
	if archive == "" {
		return nil
	}
	files, err := listArchived(archive, filepath.Base(active))
	if err != nil {
		return nil
	}
	return files
}

// judge says whether f holds a readable record, with a schemaError when the last
// one names a schema. A damaged compressed file ends where its damage begins.
func judge(ctx context.Context, f securitylog.File) (found bool, err error) {
	root, err := os.OpenRoot(f.Dir)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	file, _, err := securitylog.OpenIn(root, f.Name)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	var schema string
	if f.Packed {
		schema, found, err = unpackedLast(stoppable{ctx, file})
		if err != nil && ctx.Err() == nil && !system(err) {
			err = nil
		}
	} else {
		schema, found, err = plainLast(ctx, file)
	}
	if err == nil && schema != "" {
		err = &schemaError{path: f.Path(), schema: schema}
	}
	return found, err
}

// plainLast is last for the records of file. Only a file whose end holds no
// readable record is read whole.
func plainLast(ctx context.Context, file *os.File) (schema string, found bool, err error) {
	end, err := logicalEnd(file)
	if err != nil {
		return "", false, err
	}
	start := max(end-schemaWindow, 0)
	schema, found, err = last(stoppable{ctx, io.NewSectionReader(file, start, end-start)})
	if found || err != nil || start == 0 {
		return schema, found, err
	}
	return last(stoppable{ctx, io.NewSectionReader(file, 0, end)})
}

// unpackedLast is last for the content of the gzip stream r.
func unpackedLast(r io.Reader) (schema string, found bool, err error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return "", false, err
	}
	schema, found, err = last(zr)
	return schema, found, errors.Join(err, zr.Close())
}

// last reads r to its end, or to an error, and returns the schema of the last
// readable record before that, "" for one without. It keeps up to twice
// schemaWindow bytes, so it sees each record of at most schemaWindow bytes whole.
func last(r io.Reader) (schema string, found bool, err error) {
	kept := make([]byte, 0, 2*schemaWindow)
	for err == nil {
		if len(kept) == cap(kept) {
			if s, readable := newest(kept); readable {
				schema, found = s, true
			}
			kept = kept[:copy(kept, kept[schemaWindow:])]
		}
		var n int
		n, err = r.Read(kept[len(kept):cap(kept)])
		kept = kept[:len(kept)+n]
	}
	if s, readable := newest(bytes.TrimRight(kept, "\x00")); readable {
		schema, found = s, true
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return schema, found, err
}

// newest is the schema of the last readable record in text, "" for one without. A
// first or last line that is cut is no JSON value, so it is skipped as a damaged
// one is.
func newest(text []byte) (schema string, found bool) {
	for len(text) > 0 {
		text = bytes.TrimSuffix(text, []byte("\n"))
		start := bytes.LastIndexByte(text, '\n') + 1
		// A pointer, since the line "null" would leave a plain struct as a record.
		var line *struct {
			Schema json.RawMessage `json:"schema"`
		}
		if err := json.Unmarshal(text[start:], &line); err == nil && line != nil {
			return string(line.Schema), true
		}
		text = text[:start]
	}
	return "", false
}
