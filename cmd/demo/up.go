// Demo up: the one-command demonstration and its modes (one machine,
// standalone, built-in protection, either host of a two-host setup), the
// sources it builds from, and the administrator password prompts.

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"unicode/utf8"
)

// The first administrator of every deployment, whom the operator commands sign in as.
const upAdmin = "root"

// sources are the two checkouts up builds from: APIWard (the gateway and its
// Dashboard) and this Fetch repository (the services, Accounts and the shop).
type sources struct{ apiward, fetch string }

// up runs the demonstration with one command: on one machine by default,
// with -standalone or -local without a gateway, or as one host of a two-host
// setup with -role.
func up(args []string) (err error) {
	set := flag.NewFlagSet("up", flag.ContinueOnError)
	home := set.String("home", "", "folder for the built programs, websites and demonstration state (default: EAT40005-demo in the user's data folder)")
	fresh := set.Bool("fresh", false, "delete the earlier demonstration state, including its administrator and policy, and start over")
	stdin := set.Bool("stdin", false, "also stop when standard input closes")
	apiward := set.String("apiward", "", "APIWard checkout that builds the gateway and the Dashboard (default: ../apiward beside this repository)")
	standalone := set.Bool("standalone", false, "run the shop and services with no gateway: nothing is checked (unprotected); with -role fetch, the APIs believe the identity headers (for measurement)")
	local := set.Bool("local", false, "run the shop and services with no gateway, each API checking requests itself (built-in protection); also with -role fetch")
	role := set.String("role", "", "run one host of a two-host setup: fetch (the shop, APIs and Accounts) or gateway (APIWard)")
	bind := set.String("bind", "", "-role fetch: this host's IP address, which the gateway connects to")
	fetch := set.String("fetch", "", "-role gateway: the Fetch host's IP address")
	certs := set.String("certs", "", "-role: this host's folder from demo certs")
	tlsCert := set.String("tls-cert", "", "-role gateway: the shop's certificate chain instead of the folder's data.pem, such as certbot's fullchain.pem")
	tlsKey := set.String("tls-key", "", "-role gateway: the private key of -tls-cert")
	measure := set.Bool("measure", false, "-role fetch: measurement mode (receipts as counts with no cap, and the load-0001 to load-10000 accounts)")
	direct := set.Bool("direct", false, "one machine: let the APIs also answer direct requests without the gateway's assertion: standalone (unprotected)")
	programs := set.String("programs", "", "-role fetch: run the services, Accounts and shop already built in this folder (as in the container image) instead of building them")
	if err := set.Parse(args); err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("up takes no arguments\n" + usage)
	}
	homeDir, err := homeFolder(*home)
	if err != nil {
		return err
	}
	// A second up on a held part stops before the mode's flags or a build.
	release, err := lockHome(homeDir, homeParts(*role, *standalone || *local))
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, release())
	}()
	switch {
	case *role == "fetch":
		if err := onlyFlags(set, "home", "stdin", "role", "bind", "certs", "programs", "measure", "standalone", "local"); err != nil {
			return err
		}
		checks, err := checksOf(*standalone, *local)
		if err != nil {
			return err
		}
		return upFetch(homeDir, *bind, *certs, *programs, checks, *measure, *stdin)
	case *standalone:
		// The standalone mode has no gateway state to delete or build.
		if err := onlyFlags(set, "home", "stdin", "standalone"); err != nil {
			return err
		}
		return upStandalone(homeDir, *stdin)
	case *local:
		if err := onlyFlags(set, "home", "stdin", "local"); err != nil {
			return err
		}
		return upLocal(homeDir, *stdin)
	case *role == "gateway":
		if err := onlyFlags(set, "home", "fresh", "stdin", "apiward", "role", "fetch", "certs", "tls-cert", "tls-key"); err != nil {
			return err
		}
		host, err := gatewayRole(homeDir, *fetch, *certs, *tlsCert, *tlsKey)
		if err != nil {
			return err
		}
		return host.up(*apiward, *fresh, *stdin)
	case *role != "":
		return errors.New("-role is fetch or gateway")
	}
	if err := onlyFlags(set, "home", "fresh", "stdin", "apiward", "direct"); err != nil {
		return err
	}
	return localHost(homeDir, *direct, localAddresses(), stdinLines).up(*apiward, *fresh, *stdin)
}

type extraFlagsError struct{ extra []string }

func (e *extraFlagsError) Error() string {
	return fmt.Sprintf("this mode does not take %s\n%s", strings.Join(e.extra, ", "), usage)
}

func onlyFlags(set *flag.FlagSet, names ...string) error {
	var extra []string
	set.Visit(func(f *flag.Flag) {
		if !slices.Contains(names, f.Name) {
			extra = append(extra, "-"+f.Name)
		}
	})
	if len(extra) > 0 {
		return &extraFlagsError{extra: extra}
	}
	return nil
}

// findSources finds this Fetch repository from the working directory's module,
// so up builds the sources it is run from, and the APIWard checkout: apiward,
// or else the folder apiward beside this repository.
func findSources(apiward string) (sources, error) {
	fetch, err := fetchRepository()
	if err != nil {
		return sources{}, err
	}
	if apiward == "" {
		apiward = filepath.Join(fetch, "..", "apiward")
	}
	if apiward, err = filepath.Abs(apiward); err != nil {
		return sources{}, err
	}
	if _, err := os.Stat(filepath.Join(apiward, "cmd", "apiward")); err != nil {
		return sources{}, fmt.Errorf("%s is not an APIWard checkout: clone github.com/Alex-Zechariah-02/apiward there or pass -apiward <folder>", apiward)
	}
	return sources{apiward: apiward, fetch: fetch}, nil
}

func fetchRepository() (string, error) {
	output, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		return "", fmt.Errorf("finding the Fetch repository with the go command: %w", err)
	}
	mod := strings.TrimSpace(string(output))
	if mod == "" || mod == os.DevNull {
		return "", errors.New("run up from the Fetch repository: go run ./cmd/demo up")
	}
	fetch := filepath.Dir(mod)
	if _, err := os.Stat(filepath.Join(fetch, "cmd", "demo")); err != nil {
		return "", fmt.Errorf("%s is not the Fetch repository", fetch)
	}
	return fetch, nil
}

// removeState deletes an earlier demonstration directory, after checking it
// is one.
func removeState(state string) (err error) {
	info, statErr := os.Lstat(state)
	if errors.Is(statErr, os.ErrNotExist) {
		return nil
	}
	if statErr != nil {
		return statErr
	}
	if !info.IsDir() {
		return fmt.Errorf("not deleting %s: it is not a folder", state)
	}
	lock, err := lockDemo(state)
	if err != nil {
		return err
	}
	locked := true
	defer func() {
		if locked {
			err = errors.Join(err, lock.Close())
		}
	}()
	if err := checkDemo(state); err != nil {
		// Earlier native state is never run or migrated. An explicit -fresh
		// may replace it only when its original directory/file binding holds.
		if oldErr := checkEarlierDemo(state); oldErr != nil {
			return fmt.Errorf("not deleting %s: %w", state, errors.Join(err, oldErr))
		}
	}
	// Windows cannot rename a folder while a file in it is open.
	closeErr := lock.Close()
	locked = false
	if closeErr != nil {
		return closeErr
	}
	if err := removeFolder(state); err != nil {
		return err
	}
	fmt.Println("Deleted the earlier demonstration state.")
	return nil
}

var stdinLines = bufio.NewReader(os.Stdin)

func readLineFrom(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// The gateway's password rule: at least minPassword code points, at most maxPassword bytes.
const (
	minPassword = 15
	maxPassword = 256
)

// choosePassword asks for a new password twice. The gateway decides whether
// it is acceptable; the length check here only saves a failed enrolment.
func choosePassword(ctx context.Context) (string, error) {
	return choosePasswordFrom(ctx, stdinLines)
}

func choosePasswordFrom(ctx context.Context, r *bufio.Reader) (string, error) {
	prompt := fmt.Sprintf("Password (at least %d characters, at most %d bytes, not shown): ", minPassword, maxPassword)
	for {
		first, err := readSecretFrom(ctx, prompt, r)
		if err != nil {
			return "", err
		}
		second, err := readSecretFrom(ctx, "Repeat the password: ", r)
		if err != nil {
			return "", err
		}
		switch {
		case !utf8.ValidString(first) || utf8.RuneCountInString(first) < minPassword || len(first) > maxPassword:
			fmt.Printf("Use at least %d characters and at most %d bytes. A phrase of %d plain characters works.\n", minPassword, maxPassword, minPassword)
		case first != second:
			fmt.Println("The two passwords differ. Please enter them again.")
		default:
			return first, nil
		}
	}
}

func executable(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
