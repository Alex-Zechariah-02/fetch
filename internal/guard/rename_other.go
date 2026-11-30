// Renames where a directory sync makes them durable: plain rename(2).

//go:build !windows

package guard

import "os"

// rename renames oldpath to newpath, replacing a file there. The rename is
// durable once syncDir has synced its directory.
func rename(oldpath, newpath string) error {
	return os.Rename(oldpath, newpath)
}
