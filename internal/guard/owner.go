// Exclusive log ownership: the check before a file changes, and the release that
// ends a shutdown.

package guard

import (
	"fmt"
	"os"
)

// errIdentity refuses a change while the log's folder or lock file is not the one that
// it took: held.go keeps the records until it is.
var errIdentity = fmt.Errorf("%w: its folder or lock changed", errLogFailed)

func (l *securityLog) checkOwner() error {
	if l.owner == nil {
		return nil
	}
	if err := l.owner.Check(); err != nil {
		return fmt.Errorf("%w: %w", errIdentity, err)
	}
	return nil
}

// accept checks an opened active file. A file that looks unsafe because the folder or
// lock changed meanwhile gives errIdentity alone: ErrUnsafe would end the log for good.
func (l *securityLog) accept(file *os.File) error {
	if l.owner == nil {
		return nil
	}
	err := l.owner.Accept(file)
	if err != nil {
		if lost := l.checkOwner(); lost != nil {
			return lost
		}
	}
	return err
}

// releaseOwner gives the log's lock back. Only the end of a shutdown and a failed
// open call it: nothing can change a file of the log any more.
func (l *securityLog) releaseOwner() error {
	if l.owner == nil {
		return nil
	}
	return l.owner.Close()
}
