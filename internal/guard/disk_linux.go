// Linux: free space as an unprivileged user sees it (statfs f_bavail) and
// the device number.

package guard

import (
	"math"
	"math/bits"
	"os"
	"strconv"
	"syscall"
)

// diskOf reads dir's space and device from one open descriptor, so a
// folder swapped between the two reads cannot pair two disks.
func diskOf(dir string) (disk, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return disk{}, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer syscall.Close(fd)
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &fs); err != nil {
		return disk{}, &os.PathError{Op: "statfs", Path: dir, Err: err}
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return disk{}, &os.PathError{Op: "stat", Path: dir, Err: err}
	}
	if fs.Bsize <= 0 {
		return disk{free: -1, total: -1, id: strconv.FormatUint(st.Dev, 10)}, nil
	}
	block := uint64(fs.Bsize)
	return disk{free: blockBytes(fs.Bavail, block), total: blockBytes(fs.Blocks, block), id: strconv.FormatUint(st.Dev, 10)}, nil
}

func blockBytes(blocks, size uint64) int64 {
	high, low := bits.Mul64(blocks, size)
	if high != 0 {
		return math.MaxInt64
	}
	return bytesOf(low)
}
