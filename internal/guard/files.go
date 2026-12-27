// The log's rotated files in the log folder and the archive folder: their
// names (<stem>-<UTC time><ext>, with ".gz" once compressed; files named
// <name>.<n> by earlier versions, older the higher n), oldest first.

package guard

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// folderFull reports, under refuse, that the log folder has no room for
// another file: its rotated files and two files' room past logFiles ×
// maxLogBytes. A folder it cannot list is returned as an error.
func (l *securityLog) folderFull() (bool, error) {
	files, err := liveFiles(l.path)
	if err != nil {
		return false, err
	}
	var held int64
	for _, f := range files {
		held += min(f.Bytes, l.limit)
	}
	return held+overrun*l.limit > logFiles*l.limit, nil
}

// api is the API the log belongs to: its file name before logMarker.
func (l *securityLog) api() string {
	name, _, _ := strings.Cut(filepath.Base(l.path), logMarker)
	return name
}

// liveFiles lists the rotated files of active in its folder, oldest first, one per
// plain name.
func liveFiles(active string) ([]securitylog.File, error) {
	files, err := securitylog.Scan(filepath.Dir(active), active)
	if err != nil {
		return nil, err
	}
	sortFiles(files)
	return merge(files, func(securitylog.File, securitylog.File) bool { return false }), nil
}

// rotatedFiles lists the rotated files of active in its folder and in
// archive ("" for none), oldest first, one per plain name as merge
// decides. Live copies come first so an interrupted move can finish. A
// missing archive adds nothing. It reads files to compare them until ctx ends,
// and then lists none.
func rotatedFiles(ctx context.Context, active, archive string) ([]securitylog.File, error) {
	files, err := liveFiles(active)
	if err != nil || archive == "" {
		return files, err
	}
	archived, err := listArchived(archive, filepath.Base(active))
	if err != nil {
		return nil, err
	}
	files = append(files, archived...)
	sortFiles(files)
	files = merge(files, func(kept, f securitylog.File) bool { return sameContent(ctx, kept, f) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return files, nil
}

// sortFiles orders files oldest first, a plain file before its compressed copy.
func sortFiles(files []securitylog.File) {
	slices.SortStableFunc(files, func(a, b securitylog.File) int {
		packed := func(f securitylog.File) int {
			if f.Packed {
				return 1
			}
			return 0
		}
		return cmp.Or(securitylog.HighFirst.Compare(a, b), cmp.Compare(packed(a), packed(b)))
	})
}

// merge keeps one entry per plain name within a folder, and one across
// folders only for copies that same finds to hold the same content (an
// interrupted move): a different archived file of that name still counts toward
// the archive's bound.
func merge(files []securitylog.File, same func(kept, f securitylog.File) bool) []securitylog.File {
	kept := map[string]securitylog.File{}
	return slices.DeleteFunc(files, func(f securitylog.File) bool {
		k, found := kept[f.Plain()]
		if !found {
			kept[f.Plain()] = f
			return false
		}
		return f.Dir == k.Dir || same(k, f)
	})
}

// sameContent reports whether f holds the same content as kept: packed
// files by their stored bytes, a packed file against a plain kept by the
// original's digest in its header. An unreadable file answers false, so
// both copies count toward their folders' bounds.
func sameContent(ctx context.Context, kept, f securitylog.File) bool {
	if !f.Packed {
		return false
	}
	if kept.Packed {
		sum, err := digest(ctx, kept.Path())
		if err != nil {
			return false
		}
		other, err := digest(ctx, f.Path())
		return err == nil && sum == other
	}
	original, err := describe(ctx, kept.Path())
	if err != nil {
		return false
	}
	r, err := header(f.Path())
	return err == nil && original.Digest == r.Digest
}

// digest is the hex SHA-256 of the file's stored bytes: for a packed
// file, of the compressed file itself, not of the original it holds.
func digest(ctx context.Context, path string) (sum string, err error) {
	// #nosec G304 -- a file listed in the configured security log folders
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	return sumOf(stoppable{ctx, file})
}

// sumOf is the hex SHA-256 of what r reads.
func sumOf(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// listArchived lists the rotated files of base in the resolved archive
// folder, marked archived; a missing folder holds none.
func listArchived(archive, base string) ([]securitylog.File, error) {
	dir, err := resolveFolder(archive)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files, err := securitylog.Scan(dir, base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	for i := range files {
		files[i].Archived = true
	}
	return files, err
}

// resolveFolder is dir with every link resolved, so a path joined to it names the file that os.Stat of dir names.
func resolveFolder(dir string) (string, error) {
	return filepath.EvalSymlinks(dir)
}
