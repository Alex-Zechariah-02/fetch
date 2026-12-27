// Exclusive log ownership checks and release after writer and archiver exit.

package guard

func (l *securityLog) checkOwner() error {
	if l.owner == nil {
		return nil
	}
	return l.owner.Check()
}

func (l *securityLog) releaseOwner() error {
	l.finishRelease()
	return l.ownerErr
}

func (l *securityLog) finishRelease() {
	l.ownerOnce.Do(func() {
		if l.owner != nil {
			l.ownerErr = l.owner.Close()
		}
		if l.releasedCh != nil {
			close(l.releasedCh)
		}
	})
}

func (l *securityLog) scheduleRelease() {
	if l.owner == nil {
		return
	}
	l.lateOnce.Do(func() {
		go func() {
			defer close(l.lateDone)
			if l.archive != nil {
				<-l.archive.done
			}
			<-l.done
			l.finishRelease()
		}()
	})
}

func (l *securityLog) releasedDone() <-chan struct{} {
	if l.releasedCh == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	return l.releasedCh
}
