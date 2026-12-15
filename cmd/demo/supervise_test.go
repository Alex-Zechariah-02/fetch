// The supervision of a running demonstration: the exit of a child that
// fails as the stop begins stays queued for stop's report.

package main

import (
	"context"
	"errors"
	"testing"
)

func TestSuperviseKeepsAFailedExitDuringAStop(t *testing.T) {
	t.Parallel()
	failure := errors.New("exit status 1")
	dir := t.TempDir()
	// Both the stop and the exit are ready, and select picks one at random: 50 rounds take each path.
	for round := range 50 {
		c := newChildren(dir, 1)
		c.exited <- processExit{name: gatewayChild, err: failure}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := c.supervise(ctx, &gatewayLog{path: "gateway.log"}, nil)
		if err != nil {
			t.Fatalf("round %d: a requested stop returned %v", round, err)
		}
		select {
		case result := <-c.exited:
			if !errors.Is(result.err, failure) {
				t.Fatalf("round %d: the queued exit changed to %v", round, result.err)
			}
		default:
			t.Fatalf("round %d: the failed exit was lost", round)
		}
	}
}
