// The log's rotated files in the log folder and the archive folder: their
// names (<stem>-<UTC time><ext>, with ".gz" once compressed; files named
// <name>.<n> by earlier versions, older the higher n), oldest first.

package guard

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const packedSuffix = ".gz"

// folderFull reports, under refuse, that the log folder has no room for
// another file: its rotated files and two files' room past logFiles ×
// maxLogBytes. A folder it cannot list is returned as an error.
func (l *securityLog) folderFull() (bool, error) {
	files, err := rotatedFiles(l.path, "")
	if err != nil {
		return false, err
	}
	var held int64
	for _, f := range files {
		held += min(f.bytes, l.limit)
	}
	return held+2*l.limit > logFiles*l.limit, nil
}

// api is the API the log belongs to: its file name before logMarker.
func (l *securityLog) api() string {
	name, _, _ := strings.Cut(filepath.Base(l.path), logMarker)
	return name
}

// logFile is one rotated file.
type logFile struct {
	name, dir string
	at        time.Time
	number    int // set for an earlier version's <name>.<n>
	bytes     int64
	packed    bool
	archived  bool // archived: listed from the archive folder
}

func (f logFile) path() string  { return filepath.Join(f.dir, f.name) }
func (f logFile) plain() string { return strings.TrimSuffix(f.name, packedSuffix) }

// rotatedFiles lists the rotated files of active in its folder and in
// archive ("" for none), oldest first, one per plain name as merge
// decides. Live copies come first so an interrupted move can finish. A
// missing archive adds nothing.
func rotatedFiles(active, archive string) ([]logFile, error) {
	files, err := listRotated(filepath.Dir(active), filepath.Base(active))
	if err != nil {
		return nil, err
	}
	if archive != "" {
		archived, err := listArchived(archive, filepath.Base(active))
		if err != nil {
			return nil, err
		}
		files = append(files, archived...)
	}
	slices.SortStableFunc(files, func(a, b logFile) int {
		packed := func(f logFile) int {
			if f.packed {
				return 1
			}
			return 0
		}
		return cmp.Or(olderFirst(a, b), cmp.Compare(packed(a), packed(b)))
	})
	return merge(files), nil
}

// merge keeps one entry per plain name within a folder, and one across
// folders only for copies of the same content (an interrupted move): a
// different archived file of that name still counts toward the archive's
// bound.
func merge(files []logFile) []logFile {
	kept := map[string]logFile{}
	return slices.DeleteFunc(files, func(f logFile) bool {
		k, found := kept[f.plain()]
		if !found {
			kept[f.plain()] = f
			return false
		}
		return f.dir == k.dir || sameContent(k, f)
	})
}

// sameContent reports whether f holds the same content as kept: packed
// files by their stored bytes, a packed file against a plain kept by the
// original's digest in its header. An unreadable file answers false, so
// both copies count toward their folders' bounds.
func sameContent(kept, f logFile) bool {
	if !f.packed {
		return false
	}
	sum, err := digest(kept.path())
	if err != nil {
		return false
	}
	if kept.packed {
		other, err := digest(f.path())
		return err == nil && sum == other
	}
	r, err := header(f.path())
	return err == nil && sum == r.Digest
}

// digest is the hex SHA-256 of the file's stored bytes: for a packed
// file, of the compressed file itself, not of the original it holds.
func digest(path string) (sum string, err error) {
	// #nosec G304 -- a file listed in the configured security log folders
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// listArchived lists the rotated files of base in the resolved archive
// folder, marked archived; a missing folder holds none.
func listArchived(archive, base string) ([]logFile, error) {
	dir, err := resolveFolder(archive)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files, err := listRotated(dir, base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	for i := range files {
		files[i].archived = true
	}
	return files, err
}

// resolveFolder is dir with every link resolved, so a path joined to it names the file that os.Stat of dir names.
func resolveFolder(dir string) (string, error) {
	return filepath.EvalSymlinks(dir)
}

// olderFirst orders earlier-version files first (higher numbers are older),
// then by rotation time.
func olderFirst(a, b logFile) int {
	switch {
	case a.number > 0 && b.number > 0:
		return cmp.Compare(b.number, a.number)
	case a.number > 0:
		return -1
	case b.number > 0:
		return 1
	}
	return a.at.Compare(b.at)
}

// listRotated lists the rotated files of base found in dir.
func listRotated(dir, base string) ([]logFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext) + "-"
	var files []logFile
	for _, entry := range entries {
		f, ok := parseRotated(entry.Name(), base, stem, ext)
		// Only regular files are rotated files: opening a FIFO named like one blocks the archiver.
		if !ok || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // moved while listed
		}
		if err != nil {
			return nil, err
		}
		f.dir, f.bytes = dir, info.Size()
		files = append(files, f)
	}
	return files, nil
}

// parseRotated reads name as a rotated file of base.
func parseRotated(name, base, stem, ext string) (logFile, bool) {
	plain, packed := strings.CutSuffix(name, packedSuffix)
	f := logFile{name: name, packed: packed}
	if suffix, found := strings.CutPrefix(plain, base+"."); found {
		n, err := strconv.Atoi(suffix)
		f.number = n
		return f, err == nil && n >= 1 && strconv.Itoa(n) == suffix
	}
	middle, found := strings.CutPrefix(plain, stem)
	if !found || !strings.HasSuffix(middle, ext) {
		return logFile{}, false
	}
	at, err := time.Parse(rotatedLayout, strings.TrimSuffix(middle, ext))
	f.at = at
	return f, err == nil
}

// oldestOver picks the oldest file of one folder (the archive when archived,
// else the log folder) while that folder's files hold more than bound bytes, or -1.
func oldestOver(files []logFile, archived bool, bound int64) int {
	var held int64
	first := -1
	for i, f := range files {
		if f.archived != archived {
			continue
		}
		held += f.bytes
		if first < 0 {
			first = i
		}
	}
	if first < 0 || held <= bound {
		return -1
	}
	return first
}

// keptBytes returns the sum of bytes of each file whose path() is in kept
// and whose archived field equals archived.
func keptBytes(files []logFile, kept map[string]bool, archived bool) int64 {
	var sum int64
	for _, f := range files {
		if kept[f.path()] && f.archived == archived {
			sum += f.bytes
		}
	}
	return sum
}
