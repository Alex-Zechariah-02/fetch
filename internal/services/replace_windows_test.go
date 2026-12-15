// Windows refuses to open a file while a rename replaces it: a key load
// that meets the rotation fails once, and the next token loads the new key.

package services

import (
	"errors"

	"golang.org/x/sys/windows"
)

func replacing(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION)
}
