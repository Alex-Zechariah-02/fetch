// Who checks the demo APIs in each mode: the gateway when they run behind
// APIWard, nothing in standalone (unprotected), or each API itself in
// built-in protection. apiAccess carries the choice with the gateway key
// file it uses, so one value always pairs them. The run folder's files
// follow from it.

package main

import (
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// hostChecks is who checks the demo APIs in each mode: the gateway when
// they run behind APIWard, nothing in standalone (unprotected), or each API
// itself in built-in protection.
type hostChecks int

const (
	gatewayChecks hostChecks = iota
	noChecks
	builtinChecks
)

// apiAccess carries the checks with the key file they use: keySet is the
// gateway's public key file for gatewayChecks and empty for the other checks.
type apiAccess struct {
	checks hostChecks
	keySet string
}

var errModeConflict = errors.New("-standalone and -local exclude each other")

// requiresAssertion reports whether a host's APIs read the gateway's signed
// assertion, which only a host behind the gateway does.
func (c hostChecks) requiresAssertion() bool {
	return c == gatewayChecks
}

// checksOf is the checks the -standalone and -local flags of -role fetch select.
func checksOf(standalone, local bool) (hostChecks, error) {
	switch {
	case standalone && local:
		return 0, errModeConflict
	case standalone:
		return noChecks, nil
	case local:
		return builtinChecks, nil
	}
	return gatewayChecks, nil
}

// hostFiles are the run folder dir's files on a Fetch host: the service
// secret and the signing settings of the key in folder (ID kid) and, with
// built-in protection, that key's public half as the one key every API
// trusts and an empty blocked list.
func hostFiles(dir, folder, kid string, checks hostChecks) (map[string][]byte, error) {
	private := filepath.Join(folder, privateKeyFile)
	files := map[string][]byte{secretFile: newSecret(), signingFile: signingSettings(kid, private)}
	if checks != builtinChecks {
		return files, nil
	}
	public, err := publicHalf(private)
	if err != nil {
		return nil, err
	}
	files[publicKeyFile] = public
	localSettings(files, dir, kid)
	return files, nil
}

// publicHalf is the PKIX PEM public key of the PKCS #8 PEM private key at path.
func publicHalf(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%s holds no private key", path)
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	signer, ok := key.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("%s is not a signing key", path)
	}
	der, err := x509.MarshalPKIXPublicKey(signer.Public())
	if err != nil {
		return nil, err
	}
	return pemBlock("PUBLIC KEY", der), nil
}

// hostBanner is what a Fetch host prints once it serves the APIs from first
// to last and the shop at site. The shop is named only where a gateway
// serves it: without one, its pages load but no path routes their API calls.
func hostBanner(checks hostChecks, first, last, site, bind string) string {
	addresses := fmt.Sprintf("  APIs and Accounts: https://%s to %s\n", first, last)
	switch checks {
	case noChecks:
		return standaloneWarning + "\nFetch admits only the gateway's client certificate; its APIs check nothing else:\n" + addresses + "Press Ctrl+C to stop."
	case builtinChecks:
		return "BUILT-IN PROTECTION: no gateway; Fetch admits only the gateway's client certificate, and each API checks every request itself:\n" + addresses + "Press Ctrl+C to stop."
	case gatewayChecks:
	}
	addresses += fmt.Sprintf("  shop:              https://%s/ (for the gateway)\n", site)
	return "Fetch admits only the gateway's client certificate, and its four APIs only requests the gateway signed:\n" + addresses +
		"On the gateway host: go run ./cmd/demo up -role gateway -fetch " + bind + " -certs <gateway folder>\nPress Ctrl+C to stop."
}
