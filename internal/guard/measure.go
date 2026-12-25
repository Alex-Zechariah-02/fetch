// Each archiver pass publishes file totals and one disk observation per path.

package guard

import (
	"errors"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// freeSpace is one disk reading of the log and archive folders, in bytes;
// -1 is unknown.
type freeSpace struct {
	log, archive int64
}

// archiveStatus is the archiver's part of the /guard answer, read once so
// its members come from one moment.
type archiveStatus struct {
	usable      bool
	stored      int64
	budget      int64
	waiting     int64
	freeLog     int64
	freeArchive int64
	held        int64
	evictions   int64
	pressure    int64
}

// status reads the archiver's published counters into plain values.
func (r *archiver) status() archiveStatus {
	log, archive := r.free.Load().bytes()
	return archiveStatus{
		usable:      r.usable.Load(),
		stored:      r.stored.Load(),
		budget:      r.budget,
		waiting:     r.waiting.Load(),
		freeLog:     log,
		freeArchive: archive,
		held:        r.held.Load(),
		evictions:   r.evictions.Load(),
		pressure:    r.pressure.Load(),
	}
}

// bytes is the reading's free bytes; a reading not taken yet is unknown.
func (f *freeSpace) bytes() (log, archive int64) {
	if f == nil {
		return -1, -1
	}
	return f.log, f.archive
}

func (r *archiver) measure(readDisk func(string) (securitylog.Space, error)) error {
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

// measureFree publishes one disk reading, reading each distinct folder once. The
// disk under an archive that is away is not the archive's, so it is unknown.
func (r *archiver) measureFree(readDisk func(string) (securitylog.Space, error)) {
	free := map[string]int64{}
	for _, path := range []string{r.live, r.dir} {
		if _, read := free[path]; read {
			continue
		}
		d, err := readDisk(path)
		if err != nil {
			d = securitylog.Space{Free: -1}
		}
		free[path] = d.Free
	}
	if errors.Is(r.own.Check(), securitylog.ErrAway) {
		free[r.dir] = -1
	}
	r.free.Store(&freeSpace{log: free[r.live], archive: free[r.dir]})
}

func (r *archiver) measureArchive() error {
	files, err := securitylog.Scan(r.dir, r.log.path)
	if err != nil {
		return err
	}
	var stored int64
	for _, f := range files {
		stored += f.Bytes
	}
	// The disk can go during the listing, which then counts another folder.
	if err := r.own.Check(); err != nil {
		return err
	}
	r.stored.Store(stored)
	return nil
}
