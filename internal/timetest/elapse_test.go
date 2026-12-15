// Elapse as a test's stimulus: the wait returns once its duration has
// passed, and with the context's error when the context ends first.

package timetest

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Elapse returns no sooner than the duration, and at once with the context's
// error when the context has ended.
func TestElapse(t *testing.T) {
	t.Parallel()
	const d = 30 * time.Millisecond
	started := time.Now()
	if err := Elapse(t.Context(), d); err != nil || time.Since(started) < d {
		t.Fatalf("Elapse(%v): %v after %v", d, err, time.Since(started))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	started = time.Now()
	if err := Elapse(ctx, time.Hour); !errors.Is(err, context.Canceled) || time.Since(started) > time.Minute {
		t.Fatalf("Elapse on an ended context: %v after %v", err, time.Since(started))
	}
	if err := Elapse(ctx, 0); err != nil {
		t.Fatalf("Elapse(0): %v", err)
	}
}
