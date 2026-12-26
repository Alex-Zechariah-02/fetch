// Demo setup: a new private demonstration directory with its signing keys,
// secrets, gateway configuration and policy documents, and the gateway's
// install of the first administrator.

package main

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
	"github.com/go-jose/go-jose/v4"
)

// setup creates a new demonstration directory: a signing key pair whose
// private half stays in this directory, the service control secret, the
// gateway configuration and two policy documents for the administrator to
// stage. It then runs the gateway's install command, which prints the first
// administrator's one-time enrolment secret. An existing directory is never
// reused, so setup cannot overwrite state, and a failed setup removes the
// directory it created, private key included, so it can simply be run again.
func setup(args []string) (err error) {
	set := flag.NewFlagSet("setup", flag.ContinueOnError)
	web := set.String("web", "", "built frontend directory holding admin/ and demo/")
	gateway := set.String("gateway", "", "the apiward binary that plays the gateway")
	dir, err := parse(set, args)
	if err != nil {
		return err
	}
	if *web == "" || *gateway == "" {
		return errors.New("-web and -gateway are required")
	}
	webDir, err := filepath.Abs(*web)
	if err != nil {
		return err
	}
	ctx, stop := stopContext(nil)
	defer stop()
	if err := createDemo(ctx, dir, webDir, *gateway, os.Stdout); err != nil {
		return err
	}
	fmt.Printf("demonstration directory %s is ready; start it with: demo run -dir %s -web %s -gateway %s -services <services binary> -accounts <accounts binary>\n", dir, dir, webDir, *gateway)
	return nil
}

// createDemo does setup's work for one machine. The gateway's install output,
// which holds the enrolment secret, goes to out.
func createDemo(ctx context.Context, dir, webDir, gateway string, out io.Writer) error {
	for _, page := range []string{adminFolder, "demo"} {
		if _, err := os.Stat(filepath.Join(webDir, page, "index.html")); err != nil {
			return fmt.Errorf("-web %s has no %s/index.html: build the frontend first", webDir, page)
		}
	}
	files, err := serviceFiles(dir)
	if err != nil {
		return err
	}
	if files[assertionKeyFile], files[assertionSetFile], err = assertionKeys(); err != nil {
		return err
	}
	files[configFile] = indented(gatewayConfig(dir, webDir))
	return createState(ctx, dir, files, baselinePolicy(resolved), gateway, out)
}

// assertionKeys makes the key the gateway signs its identity assertion with
// (Ed25519 as PKCS #8, PEM; the gateway then signs EdDSA, RFC 8037) and the
// JSON Web Key Set of its public half, which the APIs verify assertions with.
// The set names the key as the gateway does: by its RFC 7638 thumbprint.
func assertionKeys() (private, set []byte, err error) {
	verifying, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	public := jose.JSONWebKey{Key: verifying, Algorithm: string(jose.EdDSA), Use: "sig"}
	thumbprint, err := public.Thumbprint(crypto.SHA256)
	if err != nil {
		return nil, nil, err
	}
	public.KeyID = base64.RawURLEncoding.EncodeToString(thumbprint)
	set, err = json.Marshal(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{public}})
	return pemBlock("PRIVATE KEY", der), set, err
}

// errCreateStopped reports a stop before the new deployment was complete; no part of it is left.
var errCreateStopped = classify(context.Canceled, errors.New("stopped while creating the deployment"))

// errHalfMade is the way on from a folder that a crash left half made: its
// owner decides, because an unidentified folder may hold anything.
var errHalfMade = errors.New("if an interrupted run left this folder half made, delete it and start again")

var errCleanup = errors.New("private directory cleanup failed")

// removeFailed removes a half-written private directory; a failure names the
// directory, which may still hold private keys to delete by hand.
func removeFailed(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return classify(errCleanup, fmt.Errorf("%s was not removed and may hold private keys; delete it: %w", dir, err))
	}
	return nil
}

// createState makes the new private directory dir holding files, the
// baseline and deny-all documents, runs the gateway's install, which ends with
// ctx, and writes the identity last: only a complete directory is identified.
// An existing directory is never reused, and a failure or a stop removes the
// directory, private keys included, so setup can simply run again.
func createState(ctx context.Context, dir string, files map[string][]byte, baseline map[string]any, gateway string, out io.Writer) (err error) {
	if err := privateDirectory(dir); err != nil {
		if errors.Is(err, os.ErrExist) {
			err = fmt.Errorf("%w; %w", err, errHalfMade)
		}
		return fmt.Errorf("creating a new demonstration directory: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, removeFailed(dir))
		}
	}()
	files[baselineFile] = indented(baseline)
	files[denyAllFile] = indented(denyAll(baseline))
	for name, content := range files {
		// These hold private keys and the shared secret, so only their owner reads them.
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			return err
		}
	}
	// #nosec G204,G702 -- runs the demonstration's own built apiward binary
	install := exec.CommandContext(ctx, gateway, "install", "--config", filepath.Join(dir, configFile), "--admin", upAdmin)
	install.Stdout, install.Stderr = out, os.Stderr
	newProcessGroup(install)
	install.Cancel = func() error { return interruptProcess(install) }
	install.WaitDelay = shutdownWait
	if err = install.Run(); err != nil {
		err = fmt.Errorf("apiward install: %w", err)
	}
	if ctx.Err() != nil {
		// An install that finished just before the stop goes too: nobody would see its enrolment secret.
		return errors.Join(errCreateStopped, err)
	}
	if err != nil {
		return err
	}
	return identifyDemo(dir)
}

// localKid names the signing key of a one-machine demonstration.
const localKid = "fetch-2026-10-a"

// serviceFiles are the files the services and Accounts run with in dir: the
// control secret and a new signing key pair with its settings.
func serviceFiles(dir string) (map[string][]byte, error) {
	private, public, err := signingKeys()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		privateKeyFile: private,
		publicKeyFile:  public,
		secretFile:     newSecret(),
		signingFile:    signingSettings(localKid, filepath.Join(dir, privateKeyFile)),
	}, nil
}

// signingKeys makes a new Accounts RS256 key pair: the private key as PKCS #8,
// the public key as PKIX, both PEM.
func signingKeys() (private, public []byte, err error) {
	// 2048 bits, the smallest RSA key the gateway accepts for Accounts tokens.
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, err
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, nil, err
	}
	return pemBlock("PRIVATE KEY", privateDER), pemBlock("PUBLIC KEY", publicDER), nil
}

func signingSettings(kid, privateKey string) []byte {
	return indented(map[string]string{"kid": kid, "private_key_file": privateKey})
}

// newSecret is a new control secret or internal call key, hex encoded.
func newSecret() []byte {
	// 32 random bytes make a 256-bit secret, the usual size for a shared secret.
	secret := make([]byte, 32)
	rand.Read(secret)
	return []byte(hex.EncodeToString(secret))
}

func indented(value any) []byte {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(data, '\n')
}

// trustedKey is a public key the gateway verifies Accounts tokens with.
type trustedKey struct {
	Kid           string `json:"kid"`
	PublicKeyFile string `json:"public_key_file"`
}

// gatewayConfig is the one-machine gateway settings: HTTP on the data
// address, this directory's signing key and its assertion key.
func gatewayConfig(dir, web string) map[string]any {
	keys := gatewayKeys{trustedKey{localKid, filepath.Join(dir, publicKeyFile)}, filepath.Join(dir, assertionKeyFile)}
	return gatewaySettings(stateFiles(dir, web), keys, map[string]any{"listen": resolved.data}, nil)
}

// gatewayKeys are the key files a gateway's settings name: the public key it
// verifies Accounts tokens with and the private key it signs its identity
// assertion with.
type gatewayKeys struct {
	accounts  trustedKey
	assertion string
}

// gatewayFiles are the files a gateway's settings name besides its keys and
// certificates. An empty dashboard serves the build embedded in the gateway.
type gatewayFiles struct{ database, audit, dashboard string }

// stateFiles are the files of a gateway whose state is in dir and whose
// Dashboard build is in web.
func stateFiles(dir, web string) gatewayFiles {
	return gatewayFiles{filepath.Join(dir, databaseFile), filepath.Join(dir, auditFile), filepath.Join(web, adminFolder)}
}

// gatewaySettings names the native controller, data listener and proxy
// settings: data holds the data listener's own members and profiles the
// upstream TLS profiles, if any. The native gateway validates this file
// before opening deployment state.
func gatewaySettings(files gatewayFiles, keys gatewayKeys, data map[string]any, profiles []tlsProfile) map[string]any {
	data["max_body_bytes"] = guard.MaxBody
	data["read_header_timeout"] = "5s"
	data["read_timeout"] = "10s"
	data["write_timeout"] = "30s"
	upstream := map[string]any{"dial_timeout": "2s", "response_header_timeout": "5s", "read_idle_timeout": "5s", "identity_key": keys.assertion}
	if len(profiles) > 0 {
		upstream["tls_profiles"] = profiles
	}
	controller := map[string]any{
		"database":       files.database,
		"audit_log":      files.audit,
		"admin_listen":   resolved.admin,
		"metrics_listen": resolved.metrics,
		"jwt":            map[string]any{"issuer": guard.Issuer, "audience": guard.Audience, "keys": []trustedKey{keys.accounts}},
	}
	if files.dashboard != "" {
		controller["admin_ui"] = files.dashboard
	}
	return map[string]any{"version": 1, "gateway": controller, "data": data, "upstream": upstream}
}

func denyAll(baseline map[string]any) map[string]any {
	policy := make(map[string]any, len(baseline))
	maps.Copy(policy, baseline)
	var operations []map[string]any
	for _, op := range mapSlice(baseline, "operations") {
		denied := make(map[string]any, len(op))
		maps.Copy(denied, op)
		denied["access"] = "deny"
		operations = append(operations, denied)
	}
	policy["operations"] = operations
	policy["permits"] = []any{}
	return policy
}
