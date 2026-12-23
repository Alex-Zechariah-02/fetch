// The built-in protection mode of demo up: the shop, the four APIs and
// Accounts with no gateway, each API checking tokens, roles, blocked
// accounts, rates and bodies itself and keeping its own security log. The
// demo process only routes each API path to its service, with the caller's
// token and no identity of its own. demo block -local changes the blocked
// list of every API of that run; the next run starts with no blocked account.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	document "github.com/Alex-Zechariah-02/apiward/policy"
	"github.com/Alex-Zechariah-02/fetch/internal/guard"
	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// localFolder is the run folder of the mode in the demo home.
const localFolder = "local"

// upLocal is demo up -local: it builds the services, Accounts and the shop,
// makes a new run folder in home with the keys, an empty blocked list and the
// security logs, and runs everything until interrupted.
func upLocal(home string, stdin bool) (err error) {
	if err := checkFree(localAddresses()); err != nil {
		return err
	}
	serviceBinary, accountsBinary, shop, err := fetchPrograms(home, "")
	if err != nil {
		return err
	}
	dir := filepath.Join(home, localFolder)
	files, err := localFiles(dir)
	if err != nil {
		return err
	}
	lock, err := prepareFolder(dir, files)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	site, err := loadWebsite(os.DirFS(shop))
	if err != nil {
		return err
	}
	listener, err := services.Listen(dataListen, services.Ingress{})
	if err != nil {
		return fmt.Errorf("the shop address: %w", err)
	}
	ctx, stop := stopContext(watchInput(stdin))
	defer stop()
	banner := fmt.Sprintf("BUILT-IN PROTECTION: no gateway; each API checks every request itself.\nSecurity logs: %s\n\nShop: http://%s/\nPress Ctrl+C to stop.", dir, dataListen)
	return serveFetch(ctx, dir, listener, apiRouter(site, nil), serviceBinary, accountsBinary, nil, apiAccess{checks: builtinChecks}, banner)
}

// localFiles are the files of one run: the services' secret and signing
// settings, the Accounts public key every API trusts, and no blocked account.
func localFiles(dir string) (map[string][]byte, error) {
	files, err := serviceFiles(dir)
	if err != nil {
		return nil, err
	}
	localSettings(files, dir, localKid)
	return files, nil
}

func localSettings(files map[string][]byte, dir, kid string) {
	keys := indented([]guard.Key{{Kid: kid, PublicKeyFile: filepath.Join(dir, publicKeyFile)}})
	empty := indented([]string{})
	files[guard.BlockedFile] = empty
	// The command owns the desired list at the root. Each service owns its durable copy.
	for _, service := range fetchServices {
		files[filepath.Join(service.name, guard.KeysFile)] = keys
		files[filepath.Join(service.name, guard.BlockedFile)] = empty
	}
}

// block is demo block -local: it adds an account to (or with -unblock removes
// it from) the blocked list of the running built-in protection mode, first in
// the run folder, then in every API through its control listener.
func block(args []string) (err error) {
	set := flag.NewFlagSet("block", flag.ContinueOnError)
	local := set.Bool("local", false, "the running built-in protection mode (the gateway blocks accounts in its Dashboard)")
	home := set.String("home", "", "the demo home of demo up -local (default: as demo up)")
	unblock := set.Bool("unblock", false, "remove the account from the list instead")
	if err := set.Parse(args); err != nil {
		return err
	}
	if !*local || set.NArg() != 1 || !document.IsSubjectID(set.Arg(0)) {
		return errors.New("use: demo block -local [-home H] [-unblock] ACCOUNT")
	}
	homeDir, err := homeFolder(*home)
	if err != nil {
		return err
	}
	dir := filepath.Join(homeDir, localFolder)
	path := filepath.Join(dir, guard.BlockedFile)
	// Held through the write, so two block commands never lose an account.
	lock, err := lockDemo(dir)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, lock.Close())
	}()
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("no built-in protection run in %s: %w", dir, err)
	}
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	account := set.Arg(0)
	list = slices.DeleteFunc(list, func(s string) bool { return s == account })
	if !*unblock {
		list = append(list, account)
	}
	slices.Sort(list)
	fmt.Printf("blocked accounts: %v (for this run only: the next demo up -local starts with none)\n", list)
	content := indented(list)
	// Replaced whole: a torn list would stop an API from starting with it.
	if err := replaceOperatorFile(path, content); err != nil {
		return err
	}
	secret, err := os.ReadFile(filepath.Join(dir, secretFile))
	if err != nil {
		return err
	}
	return putBlocked(fetchServices, content, strings.TrimSpace(string(secret)))
}

type blockedFailure struct {
	services []string
	joined   error
}

func (e *blockedFailure) Error() string { return e.joined.Error() }

func (e *blockedFailure) Unwrap() error { return e.joined }

// putBlocked replaces the blocked list of every API, trying each one even
// after a failure; every API that does not take it is named in the error.
func putBlocked(apis []demoService, list []byte, secret string) error {
	// Ten seconds an API: a listener that never answers is reported, and the rest still update.
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: refuseRedirect}
	defer client.CloseIdleConnections()
	var failed error
	failedServices := []string{}
	for _, service := range apis {
		if err := putList(client, "http://"+service.control+services.BlockedPath, list, secret); err != nil {
			failedServices = append(failedServices, service.name)
			failed = errors.Join(failed, fmt.Errorf("%s: %w; its blocked list may be the old one", service.name, err))
			continue
		}
		fmt.Printf("%-9s blocked list updated\n", service.name)
	}
	if failed == nil {
		return nil
	}
	return &blockedFailure{services: failedServices, joined: failed}
}

// putList sends one blocked list to one control address.
func putList(client *http.Client, address string, list []byte, secret string) (err error) {
	request, err := http.NewRequest(http.MethodPut, address, bytes.NewReader(list))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+secret)
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("no answer: %w", err)
	}
	defer func() {
		err = errors.Join(err, response.Body.Close())
	}()
	if response.StatusCode != http.StatusNoContent {
		return fmt.Errorf("refused (status %d)", response.StatusCode)
	}
	return nil
}
