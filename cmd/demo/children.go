// The child processes of demo run and of the modes without a gateway: started
// with their output in log files, each reaped exactly once, stopped together.

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// stopError is the failed exit of one child, whose log is in dir.
type stopError struct {
	name, dir string
	err       error
}

func (e stopError) Error() string {
	return fmt.Sprintf("%s stopped: %v; see its log in %s", e.name, e.err, e.dir)
}

func (e stopError) Unwrap() error { return e.err }

type processExit struct {
	name string
	err  error
}

var errEnded = errors.New("exit status 0")

// cause is why the child is gone, for a report of an exit nobody asked for.
func (e processExit) cause() error {
	if e.err == nil {
		return errEnded
	}
	return e.err
}

// children are the processes started for one demonstration. A watcher may
// receive from exited to report a child's exit as it happens; stop waits
// for every reaper and reports the exits nobody received.
type children struct {
	dir       string
	exited    chan processExit
	processes []*exec.Cmd
	names     []string
	reapers   sync.WaitGroup
}

// maxChildren leaves headroom over the largest mode, which starts six children.
const maxChildren = 16

var errChildLimit = errors.New("child limit reached")

func newChildren(dir string) *children {
	// One slot per child: a reaper's single send never blocks, even with no reader.
	return &children{dir: dir, exited: make(chan processExit, maxChildren)}
}

func logFile(name string) string {
	return name + ".log"
}

// logLimit bounds a child's log: a log this large at a start moves to
// <name>.previous.log, replacing the one there, so a deployment keeps at most
// two such logs per program plus the current run's output.
const logLimit = 16 << 20

// start runs binary with its output appended to <dir>/<name>.log and returns
// the log's size before the start, where this run's output begins.
func (c *children) start(name, binary string, args ...string) (int64, error) {
	if len(c.processes) == cap(c.exited) {
		return 0, errChildLimit
	}
	path := filepath.Join(c.dir, logFile(name))
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() >= logLimit {
		if err := os.Rename(path, filepath.Join(c.dir, logFile(name+".previous"))); err != nil {
			return 0, err
		}
	}
	// 0600 append: only the running user reads a log, and earlier runs' output is kept up to logLimit.
	logFile, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	info, err := logFile.Stat()
	if err != nil {
		return 0, errors.Join(err, logFile.Close())
	}
	// #nosec G204,G702 -- launches only the demonstration's built service binaries
	cmd := exec.Command(binary, args...)
	newProcessGroup(cmd)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		return 0, errors.Join(fmt.Errorf("starting %s: %w", name, err), logFile.Close())
	}
	c.processes = append(c.processes, cmd)
	c.names = append(c.names, name)
	c.reapers.Go(func() {
		err := cmd.Wait()
		err = errors.Join(err, logFile.Close())
		c.exited <- processExit{name: name, err: err}
	})
	return info.Size(), nil
}

// shutdownWait bounds how long stopping waits for the children before it kills them.
const shutdownWait = 12 * time.Second

var errShutdown = errors.New("child shutdown exceeded " + shutdownWait.String() + "; remaining processes killed")

// stop interrupts every child, waits up to shutdownWait for all of them and
// then kills the rest. It returns every child's failure.
func (c *children) stop() error {
	var failed error
	for _, process := range c.processes {
		// A process that already exited cannot be signalled; Windows then
		// reports EINVAL for the handle Wait released. Its exit is still
		// received below, so every child is reaped exactly once.
		if err := interruptProcess(process); err != nil && !errors.Is(err, os.ErrProcessDone) {
			if err := process.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.EINVAL) {
				failed = errors.Join(failed, err)
			}
		}
	}
	reaped := make(chan struct{})
	go func() {
		c.reapers.Wait()
		close(reaped)
	}()
	// 12 s: generous for a clean shutdown, short enough that a stuck child delays exit by seconds.
	timer := time.NewTimer(shutdownWait)
	defer timer.Stop()
	select {
	case <-reaped:
	case <-timer.C:
		for _, process := range c.processes {
			if err := process.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.EINVAL) {
				failed = errors.Join(failed, err)
			}
		}
		failed = errors.Join(failed, errShutdown)
		<-reaped
	}
	// Every reaper sends once into a buffer with a slot per child, so the
	// exits nobody received are all waiting here.
	for {
		select {
		case result := <-c.exited:
			if result.err != nil {
				failed = errors.Join(failed, stopError{name: result.name, dir: c.dir, err: result.err})
			}
		default:
			return failed
		}
	}
}

// awaitListening waits until every address accepts connections. It fails
// when a child exits first or the deadline passes; a cancelled ctx returns
// errCancelled.
func (c *children) awaitListening(ctx context.Context, addresses []string, deadline time.Time) error {
	for _, address := range addresses {
		for !dialable(address) {
			select {
			case result := <-c.exited:
				if c.stopping(ctx, result) {
					return errCancelled
				}
				return fmt.Errorf("%s exited during startup (%w); see %s", result.name, result.cause(), filepath.Join(c.dir, logFile(result.name)))
			case <-ctx.Done():
				return errCancelled
			// 50 ms between dials: a starting child is noticed quickly without busy-looping.
			case <-time.After(50 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("%s did not start listening; see the logs in %s", address, c.dir)
			}
		}
	}
	return nil
}

// stopping reports whether ctx has ended. The exit result, which the caller
// received, then goes back into its slot, so stop reports it with the rest.
func (c *children) stopping(ctx context.Context, result processExit) bool {
	if ctx.Err() == nil {
		return false
	}
	c.exited <- result
	return true
}

// processLine is the line on one child; the browser suites and the gateway's
// tests read the process IDs from it.
func processLine(name string, pid int) string {
	return fmt.Sprintf("  %-9s process %d", name, pid)
}

// printProcesses lists every child with its process ID.
func (c *children) printProcesses() {
	for i, p := range c.processes {
		fmt.Println(processLine(c.names[i], p.Process.Pid))
	}
}

// errCancelled reports a startup stopped by the demonstration's own stop.
var errCancelled = errors.New("stopped during startup")
