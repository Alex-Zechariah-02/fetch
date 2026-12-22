// Telling a full disk from a failed sync: a write refused for want of space
// may pass later in the same file; a failed sync never proves later writes
// durable, so it replaces the file (recover.go).

package guard

import (
	"errors"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

type syncError struct{ err error }

func (e syncError) Error() string { return e.err.Error() }
func (e syncError) Unwrap() error { return e.err }

func spaceError(err error) bool {
	var failedSync syncError
	return !errors.As(err, &failedSync) && securitylog.NoSpace(err)
}
