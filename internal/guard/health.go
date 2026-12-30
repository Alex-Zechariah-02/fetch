// Security log health state: one typed state held in an atomic integer, with
// every transition checked against the legal move table.

package guard

type logHealth int32

const (
	healthWriting logHealth = iota
	healthRotating
	healthFull
	healthDown
	healthNoSpace
	healthOpening  // no active file yet
	healthConflict // not open, because another process holds the lock
	healthFailed   // refused for good: no later attempt opens it
	healthLost     // its folder or lock is not its own any more (held.go)
)

func allowedMove(from, to logHealth) bool {
	switch from {
	case healthWriting:
		return to == healthRotating || to == healthFull || to == healthDown || to == healthNoSpace || to == healthLost
	case healthRotating:
		return to == healthWriting || to == healthFull || to == healthDown || to == healthNoSpace || to == healthLost
	case healthFull:
		return to == healthWriting || to == healthLost
	case healthDown:
		return to == healthWriting || to == healthDown || to == healthNoSpace || to == healthLost
	case healthNoSpace:
		return to == healthWriting || to == healthNoSpace || to == healthDown || to == healthLost
	case healthOpening:
		return to == healthWriting || to == healthConflict || to == healthDown || to == healthFailed || to == healthLost
	case healthConflict:
		return to == healthOpening || to == healthFailed
	case healthLost: // back to the state before, or to a replacement
		return to == healthWriting || to == healthRotating || to == healthFull || to == healthDown || to == healthNoSpace || to == healthOpening
	case healthFailed: // the end
	}
	return false
}

func (l *securityLog) currentHealth() logHealth {
	return logHealth(l.health.Load())
}

// moveHealth moves the log from expected state from to state to when the
// transition table allows it. Only openLog writes l.health otherwise, before the
// log has a second goroutine.
func (l *securityLog) moveHealth(from, to logHealth) bool {
	if !allowedMove(from, to) {
		return false
	}
	return l.health.CompareAndSwap(int32(from), int32(to))
}

// unavailable reports whether the log refuses records now.
func (l *securityLog) unavailable() bool {
	return !l.writable() || l.progress.stalled()
}

// writable reports whether the active file takes records.
func (l *securityLog) writable() bool {
	s := l.currentHealth()
	return s == healthWriting || s == healthRotating
}

// unopened reports whether the log has never had an active file.
func (l *securityLog) unopened() bool {
	s := l.currentHealth()
	return s == healthOpening || s == healthConflict || s == healthFailed
}
