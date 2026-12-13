// Each archiver pass publishes file totals and one disk observation per path.

package guard

import (
	"path/filepath"
)

// freeSpace is one disk reading of the log and archive folders, in bytes;
// -1 is unknown.
type freeSpace struct {
	log, archive int64
}

// bytes is the reading's free bytes; a reading not taken yet is unknown.
func (f *freeSpace) bytes() (log, archive int64) {
	if f == nil {
		return -1, -1
	}
	return f.log, f.archive
}

func (r *archiver) measure(readDisk func(string) (disk, error)) error {
	r.measureFree(readDisk)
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

// measureFree publishes one disk reading, reading each distinct folder once.
func (r *archiver) measureFree(readDisk func(string) (disk, error)) {
	free := map[string]int64{}
	for _, path := range []string{r.live, r.dir} {
		if _, read := free[path]; read {
			continue
		}
		d, err := readDisk(path)
		if err != nil {
			d = disk{free: -1}
		}
		free[path] = d.free
	}
	r.free.Store(&freeSpace{log: free[r.live], archive: free[r.dir]})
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
