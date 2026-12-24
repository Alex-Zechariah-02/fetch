// The flow demo up runs on a host that runs the gateway: the one-machine
// demonstration or the gateway host of a two-host setup. It builds, creates
// the deployment on the first run, starts everything, gives a new deployment
// its administrator and baseline, and runs until stopped.

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// gatewayHost is a host demo up runs the gateway on: the whole one-machine
// demonstration, or the gateway host of a two-host setup.
type gatewayHost struct {
	state     string         // the deployment's directory
	addresses []string       // every address it listens on, free before it starts
	shopURL   string         // where browsers open the shop
	reused    string         // printed when a later run reuses the state
	baseline  map[string]any // the baseline policy this run would establish
	ca        string         // the CA file its settings must name; "" on one machine
	input     *bufio.Reader  // password and stop input
	build     func(source sources) (builtPrograms, error)
	create    func(ctx context.Context, programs builtPrograms, out io.Writer) error
	run       func(ctx context.Context, programs builtPrograms, ready func()) error
}

// localHost is the one-machine demonstration with its state in home,
// listening on addresses and reading the password from input; direct is
// accessFor's choice.
func localHost(home string, direct bool, addresses []string, input *bufio.Reader) gatewayHost {
	state, web := filepath.Join(home, "state"), filepath.Join(home, "web")
	return gatewayHost{
		state:     state,
		addresses: addresses,
		input:     input,
		shopURL:   "http://" + resolved.data + "/",
		baseline:  baselinePolicy(resolved),
		build: func(source sources) (builtPrograms, error) {
			var programs builtPrograms
			var programsErr, websitesErr error
			var wait sync.WaitGroup
			wait.Go(func() {
				programs, programsErr = buildPrograms(source, filepath.Join(home, "bin"))
			})
			wait.Go(func() {
				websitesErr = buildWebsites(source, web)
			})
			wait.Wait()
			return programs, errors.Join(programsErr, websitesErr)
		},
		create: func(ctx context.Context, programs builtPrograms, out io.Writer) error {
			return createDemo(ctx, state, web, programs.gateway, out)
		},
		run: func(ctx context.Context, programs builtPrograms, ready func()) error {
			return runDemo(ctx, state, web, programs.gateway, programs.services, programs.accounts, direct, ready)
		},
	}
}

var errForeignState = errors.New("is not this demonstration's state")

// inspect reports whether the next start creates the deployment; a reused
// deployment must match this run. A folder that is not this demonstration's
// state, such as an earlier setup's, is refused and left as it is.
func (h gatewayHost) inspect() (firstRun bool, err error) {
	if _, err := os.Stat(h.state); errors.Is(err, os.ErrNotExist) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	if err := checkDemo(h.state); err != nil {
		return false, fmt.Errorf("%s %w and is left unchanged; demo up -fresh replaces an identified earlier setup; %w: %w", h.state, errForeignState, errHalfMade, err)
	}
	if err := checkReused(h.state, h.baseline, h.ca); err != nil {
		return false, err
	}
	if h.reused != "" {
		fmt.Println(h.reused)
	}
	return false, nil
}

// choose asks for the new administrator's password; nothing is created yet.
func (h gatewayHost) choose(ctx context.Context) (string, error) {
	fmt.Println("First run: choose the password for the Dashboard administrator", upAdmin+".")
	return choosePasswordFrom(ctx, h.input)
}

// enrolmentLine starts the line of apiward install's output that holds the
// first administrator's secret, as APIWard prints it
// (internal/operator/commands.go there); TestEnrolmentSecret and the
// gateway's own demo test fail if the wording changes.
const enrolmentLine = "enrolment secret for " + upAdmin + ","

// enrolmentSecret reads the first administrator's one-time enrolment secret
// from the gateway's install output.
func enrolmentSecret(install string) (string, error) {
	for line := range strings.Lines(install) {
		if strings.HasPrefix(line, enrolmentLine) {
			if _, secret, found := strings.Cut(strings.TrimSpace(line), ": "); found && secret != "" {
				return secret, nil
			}
		}
	}
	return "", errors.New("the apiward install output holds no enrolment secret")
}

// up builds the host's programs and websites from the current sources,
// creates the deployment the first time and then establishes its baseline
// policy through the Admin API, prints the public demo accounts and runs
// everything until interrupted. Later runs reuse the administrator and
// policy; services restart from seed.
func (h gatewayHost) up(apiward string, fresh, stdin bool) (err error) {
	// A running demonstration holds the ports and its program files.
	if err := checkFree(h.addresses); err != nil {
		return err
	}
	if err := settle(h.state, printLine); err != nil {
		return err
	}
	source, err := findSources(apiward)
	if err != nil {
		return err
	}
	// Without -fresh, a reused deployment is checked and a first run's
	// password chosen before the build, so a refusal or a cancelled prompt
	// costs no build and changes nothing.
	firstRun := true
	if !fresh {
		if firstRun, err = h.inspect(); err != nil {
			return err
		}
	}
	password := ""
	if firstRun && !fresh {
		if password, err = h.choose(context.Background()); err != nil {
			return err
		}
	}
	// Built before -fresh moves anything, so a failed build leaves the
	// previous deployment's database and security log in place.
	programs, err := h.build(source)
	if err != nil {
		return err
	}
	// From here a signal ends each step in order, so a stop removes a deployment that is not complete.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if fresh {
		// The password is chosen before the earlier state moves, so stopping here changes nothing.
		if password, err = h.choose(ctx); err != nil {
			return err
		}
		if err := setAside(h.state); err != nil {
			return err
		}
		// Every return below comes after the run has ended, so the folders can move.
		defer func() { err = errors.Join(err, settle(h.state, printLine)) }()
	}

	secret := ""
	if firstRun {
		// The install's standard output is kept whole, because the enrolment secret is searched for in it.
		var install bytes.Buffer
		if err := h.create(ctx, programs, &install); err != nil {
			return err
		}
		if secret, err = enrolmentSecret(install.String()); err != nil {
			showEnrolment(h.state, programs.gateway)
			return err
		}
	}

	running, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	ready := make(chan struct{})
	// The run's single result is buffered, so its goroutine never blocks if up reads it later.
	finished := make(chan error, 1)
	go func() {
		err := h.run(running, programs, func() { close(ready) })
		if cause := context.Cause(running); cause != nil && !errors.Is(cause, context.Canceled) {
			err = errors.Join(err, cause)
		}
		finished <- err
		// A prompt still waiting for its answer ends with the run.
		cancel(nil)
	}()
	// The run reports ready after admission; its 30s deadline or an interrupt ends a stuck start.
	select {
	case <-ready:
	case err := <-finished:
		return err
	}

	err = prepareGateway(running, h.state, programs.gateway, secret, password)
	if err == nil {
		err = removeEarlier(h.state, printLine)
	}
	if err != nil {
		cancel(nil)
		failure := <-finished
		if errors.Is(err, context.Canceled) {
			// The stop or the ended run interrupted the preparation: the run's result says which.
			return failure
		}
		return errors.Join(err, failure)
	}
	printSignIns()
	fmt.Printf("\nDashboard: http://%s/  (sign in as %s)\nShop:      %s\nPress Ctrl+C to stop.\n", resolved.admin, upAdmin, h.shopURL)
	if stdin {
		// Every password prompt is answered; the rest of the input only
		// signals the stop.
		input := inputEnd.start(h.input)
		select {
		case err := <-finished:
			return err
		case <-input.done:
			cancel(input.err)
		}
	}
	return <-finished
}
