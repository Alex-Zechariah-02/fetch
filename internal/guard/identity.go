// The archive folder of a security log as securitylog identifies it: the names
// of the two files, and the listing that refuses a folder that is not the
// log's own, such as the empty mount point of a disconnected disk.

package guard

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

const (
	// identityFile names the ID file in the archive folder.
	identityFile = ".fetch-archive"
	// identitySuffix ends the name of the protection folder's file about a log's archive.
	identitySuffix = ".archive"
)

// archiveOf is the archive folder dir of the log at active.
func archiveOf(active, dir string) *securitylog.Archive {
	stem := strings.TrimSuffix(active, filepath.Ext(active))
	return &securitylog.Archive{Dir: dir, Link: stem + identitySuffix, Mark: identityFile}
}

// lister lists a log's rotated files, those of archive ("" for none) included, until
// ctx ends.
type lister func(ctx context.Context, active, archive string) ([]securitylog.File, error)

// whole lists the log's files with list, or fails unless the archive is the
// log's own before and after the listing: its disk can go, or come back,
// meanwhile.
func (r *archiver) whole(ctx context.Context, list lister) ([]securitylog.File, error) {
	if err := r.own.Check(); err != nil {
		return nil, err
	}
	same, err := securitylog.SameFolder(r.dir, r.live)
	if err != nil {
		return nil, err
	}
	archive := r.dir
	if same {
		archive = ""
	}
	files, err := list(ctx, r.log.path, archive)
	if err != nil {
		return nil, err
	}
	return files, r.own.Check()
}
