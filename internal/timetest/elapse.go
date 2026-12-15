// Elapsed real time as a test stimulus: a test that measures or depends on a
// duration lets that duration pass here, on a timer its context can stop.

// Package timetest lets a set amount of real time pass in a test.
package timetest

import (
	"context"
	"time"
)

// Elapse returns once d has passed, or with the context's error when ctx
// ends first. A duration that is not positive has already passed.
func Elapse(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
