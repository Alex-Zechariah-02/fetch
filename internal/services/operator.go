// Operator files: the size bound and the bounded reader of the settings,
// key and secret files an operator gives a service.

package services

import (
	"os"

	"github.com/Alex-Zechariah-02/fetch/internal/trusted"
)

// maxOperatorFile bounds every settings, key and secret file a service
// reads; the largest, a key set of a few keys, is a few KiB.
const maxOperatorFile = 64 << 10

// readBoundedFile reads an operator file of at most maxOperatorFile bytes:
// a regular file (a FIFO or device would hang or never end), judged by check
// when not nil.
func readBoundedFile(path string, check func(os.FileInfo) error) ([]byte, error) {
	return trusted.ReadBounded(path, maxOperatorFile, check)
}
