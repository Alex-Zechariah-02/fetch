// Each archiver pass publishes file totals and one disk observation per path.

package guard

import (
	"path/filepath"
	"sync/atomic"
)

func (r *archiver) measure(readDisk func(string) (disk, error)) error {
	targets := make(map[string][]*atomic.Int64)
	targets[r.live] = append(targets[r.live], &r.freeLog)
	targets[r.dir] = append(targets[r.dir], &r.freeArchive)
	for path, fields := range targets {
		d, err := readDisk(path)
		if err != nil {
			d = disk{free: -1}
		}
		for _, field := range fields {
			field.Store(d.free)
		}
	}
	if r.live == r.dir {
		return r.measureArchive()
	}
	files, err := rotatedFiles(r.log.path, "")
	if err != nil {
		return err
	}
	r.waiting.Store(int64(len(files)))
	return nil
}

func (r *archiver) measureArchive() error {
	files, err := listRotated(r.dir, filepath.Base(r.log.path))
	if err != nil {
		return err
	}
	var stored int64
	for _, f := range files {
		stored += f.bytes
	}
	r.stored.Store(stored)
	return nil
}
