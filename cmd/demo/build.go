// The build and first-run steps of demo up: the gateway, services and Accounts
// programs, both websites, and a new deployment's administrator and baseline.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// builtPrograms are the program files demo up runs.
type builtPrograms struct{ gateway, services, accounts string }

// buildPrograms builds the gateway, services and Accounts programs into bin,
// every time, so the demonstration always runs the current sources.
func buildPrograms(source sources, bin string) (builtPrograms, error) {
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return builtPrograms{}, err
	}
	var gateway, services, accounts string
	var gatewayErr, servicesErr error
	var wait sync.WaitGroup
	wait.Go(func() {
		gateway, gatewayErr = buildProgram("apiward", source.apiward, bin)
	})
	wait.Go(func() {
		services, accounts, servicesErr = buildServices(source.fetch, bin)
	})
	wait.Wait()
	if err := errors.Join(gatewayErr, servicesErr); err != nil {
		return builtPrograms{}, err
	}
	return builtPrograms{gateway, services, accounts}, nil
}

func buildServices(fetch, bin string) (services, accounts string, err error) {
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return "", "", err
	}
	var servicesErr, accountsErr error
	var wait sync.WaitGroup
	wait.Go(func() {
		services, servicesErr = buildProgram("services", fetch, bin)
	})
	wait.Go(func() {
		accounts, accountsErr = buildProgram("accounts", fetch, bin)
	})
	wait.Wait()
	return services, accounts, errors.Join(servicesErr, accountsErr)
}

// fetchPrograms are the services and Accounts programs and the shop's folder
// a Fetch host runs: built into home from this checkout, or, when programs is
// set, the ones already built in that folder (the container image's), which
// holds services, accounts and shop/.
func fetchPrograms(home, programs string) (services, accounts, shop string, err error) {
	if programs != "" {
		services, accounts, shop = filepath.Join(programs, executable("services")), filepath.Join(programs, executable("accounts")), filepath.Join(programs, "shop")
		for _, file := range []string{services, accounts, filepath.Join(shop, "index.html")} {
			if _, err := os.Stat(file); err != nil {
				return "", "", "", fmt.Errorf("-programs: %w", err)
			}
		}
		// 0700: other local users cannot read the built programs, copied websites or keys.
		return services, accounts, shop, os.MkdirAll(home, 0o700)
	}
	fetch, err := fetchRepository()
	if err != nil {
		return "", "", "", err
	}
	shop = filepath.Join(home, "web", shopFolder)
	if services, accounts, err = buildServices(fetch, filepath.Join(home, "bin")); err != nil {
		return "", "", "", err
	}
	return services, accounts, shop, buildWebsite(filepath.Join(fetch, "client"), shop)
}

// buildProgram builds ./cmd/<name> of the module in folder into bin.
func buildProgram(name, folder, bin string) (string, error) {
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return "", err
	}
	fmt.Println("Building the", name, "program...")
	output := filepath.Join(bin, executable(name))
	build := exec.Command("go", "build", "-trimpath", "-o", output, "./cmd/"+name)
	build.Dir = folder
	if log, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building %s: %w\n%s", name, err, log)
	}
	return output, nil
}

// The folders of the Dashboard build and the shop build inside the web folder.
const (
	adminFolder = "admin"
	shopFolder  = "demo"
)

// buildWebsites builds the Dashboard (APIWard's dashboard folder) and the shop
// (this repository's client folder) into web: adminFolder is served by the
// gateway, shopFolder by the demo process.
func buildWebsites(source sources, web string) error {
	// Both before either build: a refusal leaves both websites as they are.
	for _, name := range []string{adminFolder, shopFolder} {
		if err := checkSwap(filepath.Join(web, name), builtWebsite); err != nil {
			return err
		}
	}
	var dashboardErr, clientErr error
	var wait sync.WaitGroup
	wait.Go(func() {
		dashboardErr = buildWebsite(filepath.Join(source.apiward, "dashboard"), filepath.Join(web, adminFolder))
	})
	wait.Go(func() {
		clientErr = buildWebsite(filepath.Join(source.fetch, "client"), filepath.Join(web, shopFolder))
	})
	wait.Wait()
	return errors.Join(dashboardErr, clientErr)
}

// installed reports whether folder holds a finished npm install no older than its
// lockfile: npm writes node_modules/.package-lock.json only once an install
// completes, so an install that stopped part-way counts as absent.
func installed(folder string) bool {
	record, err := os.Stat(filepath.Join(folder, "node_modules", ".package-lock.json"))
	if err != nil {
		return false
	}
	lock, err := os.Stat(filepath.Join(folder, "package-lock.json"))
	if err != nil {
		return false
	}
	return !record.ModTime().Before(lock.ModTime())
}

// buildWebsite builds the website in folder and replaces target with a copy
// of its build.
func buildWebsite(folder, target string) error {
	// Install unless a finished install is there: a full reinstall on every build is slow.
	if !installed(folder) {
		fmt.Println("Installing the", folder, "packages...")
		if err := npm(folder, "ci", "--no-audit", "--no-fund"); err != nil {
			return err
		}
	}
	fmt.Println("Building the", folder+"...")
	if err := npm(folder, "run", "build"); err != nil {
		return err
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	if err := checkSwap(target, builtWebsite); err != nil {
		return err
	}
	// Copy beside target first: a failed copy keeps the deployed website.
	return replaceFolder(target, func(staged string) error {
		if err := os.CopyFS(staged, os.DirFS(filepath.Join(folder, "dist"))); err != nil {
			return fmt.Errorf("copying the %s build: %w", folder, err)
		}
		return nil
	})
}

type npmError struct {
	args   []string
	dir    string
	err    error
	output []byte
}

func (e *npmError) Error() string {
	return fmt.Sprintf("npm %s in %s: %v\n%s", strings.Join(e.args, " "), e.dir, e.err, e.output)
}

func (e *npmError) Unwrap() error {
	return e.err
}

func npm(dir string, args ...string) error {
	command := exec.Command("npm", args...)
	command.Dir = dir
	if log, err := command.CombinedOutput(); err != nil {
		return &npmError{args: args, dir: dir, err: err, output: log}
	}
	return nil
}

type upstreamMismatch struct{ before, now []string }

func (e *upstreamMismatch) Error() string {
	return fmt.Sprintf("this deployment sends its APIs to %s, this run to %s: run with the earlier address, or start over with -fresh", strings.Join(e.before, ", "), strings.Join(e.now, ", "))
}

var errUnreadableBaseline = errors.New("this deployment's " + baselineFile + " cannot be read")

var errCertMismatch = errors.New("this deployment's settings name the certificates")

// checkReused compares a deployment a later run reuses with what this run
// would create. It refuses when the stored baseline sends the APIs to other
// hosts, when the settings name another certificate folder for Fetch, or when
// either cannot be read, since the gateway would then reach the wrong Fetch or
// with old certificates; it notes when only the baseline's content differs, as
// the confirmed policy stays as it is.
func checkReused(state string, baseline map[string]any, ca string) error {
	stored, err := os.ReadFile(filepath.Join(state, baselineFile))
	if err != nil {
		return err
	}
	want := indented(baseline)
	before, err := upstreamAddresses(stored)
	if err != nil {
		return fmt.Errorf("%w (%w): start over with -fresh", errUnreadableBaseline, err)
	}
	now, err := upstreamAddresses(want)
	if err != nil {
		return err
	}
	if !slices.Equal(before, now) {
		return &upstreamMismatch{before: before, now: now}
	}
	if ca != "" {
		named, err := settingsCA(state)
		if err != nil {
			return fmt.Errorf("this deployment's settings cannot be read (%w): start over with -fresh", err)
		}
		if named != ca {
			return fmt.Errorf("%w in %s, this run %s: pass the earlier folder, or start over with -fresh", errCertMismatch, filepath.Dir(named), filepath.Dir(ca))
		}
	}
	if !bytes.Equal(stored, want) {
		fmt.Println("Note: this version's baseline policy differs from the one this deployment started with; its confirmed policy is unchanged (compare them in the Dashboard's Changes page, or start over with -fresh).")
	}
	return nil
}

// upstreamAddresses is the address, port included, of every upstream in a
// baseline document, in order: a port moved alone also sends traffic elsewhere.
func upstreamAddresses(document []byte) ([]string, error) {
	var policy struct {
		Upstreams []struct {
			Dial string `json:"dial"`
			URL  string `json:"url"`
		} `json:"upstreams"`
	}
	if err := json.Unmarshal(document, &policy); err != nil {
		return nil, err
	}
	addresses := []string{}
	for _, upstream := range policy.Upstreams {
		addresses = append(addresses, strings.TrimPrefix(upstream.URL, "https://")+upstream.Dial)
	}
	return addresses, nil
}

// settingsCA is the CA file the Fetch TLS profile of state's settings names.
func settingsCA(state string) (string, error) {
	data, err := os.ReadFile(filepath.Join(state, configFile))
	if err != nil {
		return "", err
	}
	var settings struct {
		Upstream struct {
			Profiles []tlsProfile `json:"tls_profiles"`
		} `json:"upstream"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", err
	}
	for _, profile := range settings.Upstream.Profiles {
		if profile.ID == fetchProfile {
			return profile.CAFile, nil
		}
	}
	return "", fmt.Errorf("%s names no %s TLS profile", configFile, fetchProfile)
}

// printSignIns prints only the deliberately public fictional demo credentials.
func printSignIns() {
	fmt.Println("\nFetch demo accounts (all fictional). Password: " + services.DemoPassword)
	fmt.Printf("%-14s %-22s %-24s %-20s %-8s %s\n", "Subject", "Name", "Email", "Roles", "Merchant", "Home")
	for _, user := range services.Users() {
		merchant := ""
		if user.Merchant != nil {
			merchant = *user.Merchant
		}
		fmt.Printf("%-14s %-22s %-24s %-20s %-8s %s\n", user.ID, user.Name, user.Email, strings.Join(user.Roles, ","), merchant, user.Home)
	}
}
