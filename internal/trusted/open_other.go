// Opening an operator file for reading where no FIFO can be swapped in.

//go:build !unix

package trusted

import "os"

func openRead(path string) (*os.File, error) {
	// #nosec G304 -- an operator-configured key or settings file
	return os.Open(path)
}
