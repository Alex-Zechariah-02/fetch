// Windows ties a file's replacement to its open handles: opening a file
// while a rename replaces it fails, and a rename over an open file is refused.

package services

import (
	"errors"

	"golang.org/x/sys/windows"
)

// replacing reports a key load that met a rename: the next token loads the new key.
func replacing(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}

// refused reports a rename over a file a reader holds open.
func refused(err error) bool {
	return errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
