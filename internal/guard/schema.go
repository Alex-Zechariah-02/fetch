// The check before a start changes anything in the log. This version writes
// records without a schema, so a newest record that names one was written by a
// later version, whose files this one cannot continue: the start is refused.
// The active file decides, or the newest rotated file when it is missing or
// holds no readable record. Only the end of a file is kept in memory.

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

// schemaWindow is how much of a file's end is searched for a readable record:
// hundreds of ordinary records, so one that a crash cut never hides the rest.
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
		text, err := ending(ctx, securitylog.File{Dir: filepath.Dir(active), Name: filepath.Base(active)})
		if err != nil {
			return err
		}
		if found, err := judge(active, text); found {
			return err
		}
	}
	files, err := liveFiles(active)
	if err != nil {
		return err
	}
	files = append(files, reachable(active, archive)...)
	if len(files) == 0 {
		return nil
	}
	newest := slices.MaxFunc(files, securitylog.HighFirst.Compare)
	text, err := ending(ctx, newest)
	if err != nil {
		return err
	}
	_, err = judge(newest.Path(), text)
	return err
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

// judge says whether text holds a readable record, with a schemaError when the
// last one names a schema. A first line that the window cut is no JSON value, so
// it is skipped as a damaged one is.
func judge(path string, text []byte) (bool, error) {
	for len(text) > 0 {
		text = bytes.TrimSuffix(text, []byte("\n"))
		start := bytes.LastIndexByte(text, '\n') + 1
		// A pointer, since the line "null" would leave a plain struct as a record.
		var line *struct {
			Schema json.RawMessage `json:"schema"`
		}
		if err := json.Unmarshal(text[start:], &line); err != nil || line == nil {
			text = text[:start]
			continue
		}
		if line.Schema == nil {
			return true, nil
		}
		return true, &schemaError{path: path, schema: string(line.Schema)}
	}
	return false, nil
}

// ending returns the end of f's records, at least schemaWindow bytes of them
// where f has as many, without the zero tail. A damaged compressed file ends where
// its damage begins.
func ending(ctx context.Context, f securitylog.File) (text []byte, err error) {
	root, err := os.OpenRoot(f.Dir)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	file, _, err := securitylog.OpenIn(root, f.Name)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if f.Packed {
		text, err := unpackedEnd(stoppable{ctx, file})
		if err != nil && ctx.Err() == nil && !system(err) {
			return text, nil
		}
		return text, err
	}
	end, err := logicalEnd(file)
	if err != nil {
		return nil, err
	}
	start := max(end-schemaWindow, 0)
	return lastBytes(io.NewSectionReader(file, start, end-start))
}

// unpackedEnd is lastBytes for the content of the gzip stream r.
func unpackedEnd(r io.Reader) ([]byte, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	text, err := lastBytes(zr)
	return text, errors.Join(err, zr.Close())
}

// lastBytes reads r to its end and returns its last schemaWindow bytes, or up to
// twice as many, in a buffer of that size.
func lastBytes(r io.Reader) ([]byte, error) {
	kept := make([]byte, 0, 2*schemaWindow)
	for {
		if len(kept) == cap(kept) {
			kept = kept[:copy(kept, kept[schemaWindow:])]
		}
		n, err := r.Read(kept[len(kept):cap(kept)])
		kept = kept[:len(kept)+n]
		if errors.Is(err, io.EOF) {
			return bytes.TrimRight(kept, "\x00"), nil
		}
		if err != nil {
			return kept, err
		}
	}
}
