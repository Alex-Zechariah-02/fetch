// The container images. demo certs also writes the APIWard image's settings
// into the gateway folder, which is mounted read-only where the image reads
// them; demo prepare then gives that new gateway its administrator and
// baseline, as demo up does on a first run; demo health is the Fetch image's
// health check.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/netip"
	"path"
	"sync"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/services"
)

// Where the APIWard image reads its settings, keys and certificates (the
// gateway folder of demo certs, mounted read-only) and keeps its database
// and audit log (a local volume).
const (
	imageConfig   = "/etc/apiward"
	imageState    = "/var/lib/apiward"
	imageSettings = "apiward.json"
)

var errUnavailable = errors.New("the gateway reports unavailable: it has no usable state; after an interrupted first install, " +
	"remove the gateway volume with `docker compose down -v`, then repeat the documented install, start and setup commands")

// addImageFiles adds to gateway, the gateway folder's files, the APIWard
// image's settings, which name the folder's files under imageConfig, and the
// deny-all and baseline documents that demo prepare establishes.
func addImageFiles(gateway map[string][]byte, fetch netip.Addr) error {
	kid, err := keyID(gateway[publicKeyFile])
	if err != nil {
		return fmt.Errorf("the Accounts public key: %w", err)
	}
	in := func(name string) string { return path.Join(imageConfig, name) }
	files := gatewayFiles{database: path.Join(imageState, databaseFile), audit: path.Join(imageState, auditFile)}
	gateway[imageSettings] = indented(hostSettings(files, kid, in, in(dataCertFile), in(dataKeyFile)))
	baseline := deployedBaseline(resolved, fetch)
	gateway[baselineFile] = indented(baseline)
	gateway[denyAllFile] = indented(denyAll(baseline))
	return nil
}

// prepare gives a new gateway, started from the APIWard image with the
// settings of the gateway folder certs, its administrator and baseline
// policy through the Admin API on this host's loopback address. It asks for
// the enrolment secret and a new password, or resumes with the existing password.
func prepare(args []string) error {
	set := flag.NewFlagSet("prepare", flag.ContinueOnError)
	certs := set.String("certs", "", "the gateway folder from demo certs")
	if err := set.Parse(args); err != nil {
		return err
	}
	if set.NArg() != 0 {
		return errors.New("prepare takes only -certs\n" + usage)
	}
	folder, err := certFolder(*certs, baselineFile, denyAllFile)
	if err != nil {
		return err
	}
	admin := newAdminClient()
	mode, err := awaitAdmin(admin)
	if err != nil {
		return err
	}
	switch mode {
	case "bootstrap_locked":
		secret, password, err := bootstrapInput(context.Background())
		if err != nil {
			return err
		}
		if err := bootstrapGateway(admin, folder, secret, password, func() (string, error) { return choosePassword(context.Background()) }); err != nil {
			return err
		}
	case "normal":
		if err := signInBaseline(admin, folder, func() (string, error) { return readSecretLine(context.Background(), passwordPrompt) }); err != nil {
			return err
		}
	case "unavailable":
		return errUnavailable
	default:
		return fmt.Errorf("the gateway reports state %q: prepare requires bootstrap or normal mode", mode)
	}
	printSignIns()
	fmt.Printf("\nDashboard: http://%s/  (sign in as %s)\n", resolved.admin, upAdmin)
	return nil
}

// adminWait bounds how long prepare waits for a gateway container that was
// just started: it opens its database and the Admin API within seconds.
const adminWait = 30 * time.Second

// awaitAdmin returns the state once the Admin API answers within adminWait;
// otherwise the error includes the last failure.
func awaitAdmin(admin *adminClient) (string, error) {
	// One deadline bounds every probe, so a probe that stalls ends with the wait.
	ctx, cancel := context.WithTimeout(context.Background(), adminWait)
	defer cancel()
	// One probe a second keeps the wait responsive without hammering a gateway that is starting.
	probe := time.NewTicker(time.Second)
	defer probe.Stop()
	for {
		mode, err := admin.health(ctx)
		if ctx.Err() != nil {
			return "", errors.Join(err, ctx.Err())
		}
		if err == nil {
			return mode, nil
		}
		select {
		case <-ctx.Done():
			return "", errors.Join(err, ctx.Err())
		case <-probe.C:
		}
	}
}

// health succeeds once every Fetch service's control listener on this host
// answers HTTP as that service: the Fetch image's health check. A request
// without the control secret is refused (401) by the service's own handler,
// so a listener that accepts connections but serves nothing fails it.
func health(args []string) error {
	if len(args) != 0 {
		return errors.New("health takes no arguments\n" + usage)
	}
	// Two seconds an answer, all services at once: the image's probe allows five
	// for the whole check, which five answers in turn could exceed.
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, CheckRedirect: refuseRedirect}
	return probe(client, resolved.services)
}

// probe asks every service in list at once and joins the failures.
func probe(client *http.Client, list []demoService) error {
	failures := make([]error, len(list))
	var wait sync.WaitGroup
	for i, service := range list {
		wait.Go(func() {
			if err := answers(client, service); err != nil {
				failures[i] = fmt.Errorf("%s does not answer on %s: %w", service.name, service.control, err)
			}
		})
	}
	wait.Wait()
	return errors.Join(failures...)
}

// answers checks that service's control listener answers an unauthenticated
// request with the service's own refusal.
func answers(client *http.Client, service demoService) error {
	response, err := client.Get("http://" + service.control + services.StatePath)
	if err != nil {
		return err
	}
	if err := response.Body.Close(); err != nil {
		return err
	}
	if response.StatusCode != http.StatusUnauthorized || response.Header.Get("X-Service") != service.name {
		return fmt.Errorf("status %d from %q", response.StatusCode, response.Header.Get("X-Service"))
	}
	return nil
}
