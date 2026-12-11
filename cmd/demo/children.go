// The child processes of demo run and of the modes without a gateway: started
// with their output in log files, each reaped exactly once, stopped together.

package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// stopError keeps the joined stop text while carrying its child names and timeout.
type stopError struct {
	err      error
	names    []string
	exceeded bool
}

func (e *stopError) Error() string { return e.err.Error() }
func (e *stopError) Unwrap() error { return e.err }

// processExit is one child's exit.
type processExit struct {
	name string
	err  error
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
	// keySet, when set, is the gateway's public key file: the four APIs
	// then answer only requests carrying its signed assertion.
	keySet string
}

func newChildren(dir string, capacity int) *children {
	// One slot per child: a reaper's single send never blocks, even with no reader.
	return &children{dir: dir, exited: make(chan processExit, capacity)}
}

// logFile is the log file name of the child name.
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
	cmd := exec.Command(binary, args...)
	newProcessGroup(cmd)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		return 0, errors.Join(fmt.Errorf("starting %s: %w", name, err), logFile.Close())
	}
	c.processes = append(c.processes, cmd)
	c.names = append(c.names, name)
	c.reapers.Add(1)
	go func() {
		defer c.reapers.Done()
		err := cmd.Wait()
		err = errors.Join(err, logFile.Close())
		c.exited <- processExit{name: name, err: err}
	}()
	return info.Size(), nil
}

// shutdownWait bounds how long stopping waits for the children before it kills them.
const shutdownWait = 12 * time.Second

// stop interrupts every child, waits up to shutdownWait for all of them and
// then kills the rest. It returns every child's failure.
func (c *children) stop() error {
	var report stopError
	for _, process := range c.processes {
		// A process that already exited cannot be signalled. Its exit is
		// still received below, so every child is reaped exactly once.
		if err := interruptProcess(process); err != nil && !errors.Is(err, os.ErrProcessDone) {
			if err := process.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				report.err = errors.Join(report.err, err)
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
			if err := process.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				report.err = errors.Join(report.err, err)
			}
		}
		report.exceeded = true
		report.err = errors.Join(report.err, fmt.Errorf("child shutdown exceeded %v; remaining processes killed", shutdownWait))
		<-reaped
	}
	// Every reaper sends once into a buffer with a slot per child, so the
	// exits nobody received are all waiting here.
	for {
		select {
		case result := <-c.exited:
			if result.err != nil {
				report.names = append(report.names, result.name)
				report.err = errors.Join(report.err, fmt.Errorf("%s stopped: %w; see its log in %s", result.name, result.err, c.dir))
			}
		default:
			if report.err == nil {
				return nil
			}
			return &report
		}
	}
}

// fetchHost is how the Fetch host of a two-host setup serves the APIs,
// Accounts and the shop: on the address bind, over TLS that admits only the
// gateway's client certificate, the four APIs answering only requests that
// carry the assertion the gateway signed for them.
type fetchHost struct {
	bind    netip.Addr
	ingress services.Ingress
	keySet  string // the gateway's public key file from demo certs
	measure bool   // the services and Accounts run in measurement mode
}

func serviceListen(name string) (string, error) {
	for _, service := range fetchServices {
		if service.name == name {
			return service.listen, nil
		}
	}
	return "", fmt.Errorf("unknown service %q", name)
}

// startServices starts the four Fetch APIs and Accounts with the control
// secret and signing settings in dir and new internal call keys written there, on this machine's loopback addresses or, with host,
// on the Fetch host's address, and returns every address they listen on. The
// calls between services stay on loopback either way. With protect, each
// checks requests itself with the settings in its subdirectory (built-in protection).
func (c *children) startServices(dir, serviceBinary, accountsBinary string, host *fetchHost, protect bool) ([]string, error) {
	inventory, err := serviceListen("inventory")
	if err != nil {
		return nil, err
	}
	orders, err := serviceListen("orders")
	if err != nil {
		return nil, err
	}
	secret := filepath.Join(dir, secretFile)
	if err := newKeys(dir); err != nil {
		return nil, fmt.Errorf("writing the internal call keys: %w", err)
	}
	if host != nil {
		c.keySet = host.keySet
	}
	var addresses []string
	for _, f := range fetchServices {
		binary := serviceBinary
		listen := f.listen
		args := []string{"-control", f.control, "-control-secret", secret}
		if host != nil {
			listen = deployedAddress(f.listen, host.bind)
			args = append(args, "-tls-cert", host.ingress.Certificate, "-tls-key", host.ingress.Key, "-client-ca", host.ingress.ClientCA)
		}
		args = append(args, "-listen", listen)
		if protect {
			args = append(args, "-local-security", filepath.Join(dir, f.name), "-local-security-trusted-proxy", localProxyAddress)
		}
		// Accounts takes the account for refresh and me from the gateway,
		// so it requires the assertion there too; signing in stays open.
		if c.keySet != "" {
			args = append(args, "-gateway-key", c.keySet)
		}
		if host != nil && host.measure {
			args = append(args, "-measure")
		}
		if f.name == "accounts" {
			binary = accountsBinary
			args = append(args, "-signing-settings", filepath.Join(dir, signingFile))
		} else {
			args = append(args, "-service", f.name, "-keys", dir)
		}
		switch f.name {
		case "orders":
			args = append(args, "-inventory", "http://"+inventory)
		case "reports", "support":
			// Reports reads order history and Support checks a ticket's order at Orders.
			args = append(args, "-orders", "http://"+orders)
		}
		if _, err := c.start(f.name, binary, args...); err != nil {
			return nil, err
		}
		addresses = append(addresses, listen, f.control)
	}
	return addresses, nil
}

// keyFiles name the internal call key file of each calling service.
func keyFiles() []string {
	var names []string
	for _, name := range services.Callers() {
		names = append(names, services.KeyFile(name))
	}
	return names
}

// newKeys writes a new internal call key for each calling service into dir,
// as <service>.key readable by its owner only, for this run alone: an old
// file is removed first, so a link left in its place is never written through.
func newKeys(dir string) error {
	for _, name := range keyFiles() {
		path := filepath.Join(dir, name)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = file.Write(newSecret())
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return nil
}

// awaitListening waits until every address accepts connections. It fails
// when a child exits first or the deadline passes; a cancelled ctx returns
// errCancelled.
func (c *children) awaitListening(ctx context.Context, addresses []string, deadline time.Time) error {
	for _, address := range addresses {
		for !dialable(address) {
			select {
			case result := <-c.exited:
				return fmt.Errorf("%s exited during startup (%w); see %s", result.name, result.err, filepath.Join(c.dir, logFile(result.name)))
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

// printProcesses lists every child with its process ID.
func (c *children) printProcesses() {
	for i, p := range c.processes {
		fmt.Printf("  %-9s process %d\n", c.names[i], p.Process.Pid)
	}
}

// errCancelled reports a startup stopped by the demonstration's own stop.
var errCancelled = errors.New("stopped during startup")
