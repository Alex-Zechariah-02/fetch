// Exclusive log ownership: the check before a file changes, and the release that
// ends a shutdown.

package guard

func (l *securityLog) checkOwner() error {
	if l.owner == nil {
		return nil
	}
	return l.owner.Check()
}

// releaseOwner gives the log's lock back. Only the end of a shutdown and a failed
// open call it: nothing can change a file of the log any more.
func (l *securityLog) releaseOwner() error {
	if l.owner == nil {
		return nil
	}
	return l.owner.Close()
}
