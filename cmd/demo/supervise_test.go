// The start and supervision of a demonstration, with and without a gateway: the
// exit of a child that fails as the stop begins stays queued for stop's report.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSuperviseKeepsAFailedExitDuringAStop(t *testing.T) {
	t.Parallel()
	keepsFailedExit(t, gatewayChild, func(ctx context.Context, c *children) error {
		return c.supervise(ctx, &gatewayLog{path: "gateway.log"}, nil)
	})
}

func TestAttendKeepsAFailedExitDuringAStop(t *testing.T) {
	t.Parallel()
	keepsFailedExit(t, "orders", func(ctx context.Context, c *children) error {
		return c.attend(ctx, nil)
	})
}

func TestStartKeepsAFailedExitDuringAStop(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "gateway.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, start := range map[string]func(ctx context.Context, c *children) error{
		"listening": func(ctx context.Context, c *children) error {
			// Nothing ever accepts a connection on port 0.
			return c.awaitListening(ctx, []string{"127.0.0.1:0"}, time.Now().Add(promptBound))
		},
		"admission": func(ctx context.Context, c *children) error {
			_, _, err := c.awaitAdmission(ctx, &gatewayLog{path: path}, time.Now().Add(promptBound))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keepsFailedExit(t, gatewayChild, func(ctx context.Context, c *children) error {
				if err := start(ctx, c); !errors.Is(err, errCancelled) {
					return fmt.Errorf("the start returned %w", err)
				}
				return nil
			})
		})
	}
}

func TestStartReportsAnExitWithoutAnError(t *testing.T) {
	t.Parallel()
	c := newChildren(t.TempDir())
	c.exited <- processExit{name: gatewayChild}
	if err := c.awaitListening(t.Context(), []string{"127.0.0.1:0"}, time.Now().Add(promptBound)); !errors.Is(err, errEnded) {
		t.Fatalf("a child that ended during the start: %v, want %v", err, errEnded)
	}
}

// keepsFailedExit fails when watch, called as a stop and the failed exit of
// the child name are both ready, returns an error or loses the exit.
func keepsFailedExit(t *testing.T, name string, watch func(ctx context.Context, c *children) error) {
	t.Helper()
	failure := errors.New("exit status 1")
	dir := t.TempDir()
	// Both the stop and the exit are ready, and select picks one at random: 50 rounds take each path.
	for round := range 50 {
		c := newChildren(dir)
		c.exited <- processExit{name: name, err: failure}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := watch(ctx, c)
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
