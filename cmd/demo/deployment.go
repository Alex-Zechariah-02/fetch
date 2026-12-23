// The demonstration directory's identity, which binds state-changing demo
// commands to the directory and files setup made; demo rebind accepts a
// settings file changed by hand; the operator lock keeps two key changes apart.

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const (
	identityFile = "demo.json"
	// identityFormat names this layout of demo.json; demos made before it left
	// caddy.json and fixture.secret instead.
	identityFormat = "fetch-demo-1"
	legacyConfig   = "caddy.json"
	legacySecret   = "fixture.secret"
	lockFile       = "operator.lock"
)

// demoIdentity binds state-changing demonstration operations to the exact
// directory and files setup created. It grants no policy or admin authority.
type demoIdentity struct {
	Format       string `json:"format"`
	Directory    string `json:"directory"`
	Config       string `json:"config_sha256"`
	SecretDigest string `json:"service_secret_sha256"`
}

func demoDigest(path string) (string, error) {
	// A digest covers every byte, so the whole file is read and no size cap applies.
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// secretDigest is the digest of dir's service secret, or "" for a gateway
// host's directory, which holds none: the identity binds the secret's absence
// as firmly as its content.
func secretDigest(dir string) (string, error) {
	digest, err := demoDigest(filepath.Join(dir, secretFile))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return digest, err
}

func identifyDemo(dir string) error {
	config, err := demoDigest(filepath.Join(dir, configFile))
	if err != nil {
		return err
	}
	secret, err := secretDigest(dir)
	if err != nil {
		return err
	}
	identity := demoIdentity{Format: identityFormat, Directory: dir, Config: config, SecretDigest: secret}
	// The identity names the directory and both digests; it is created readable by its owner only.
	return replaceFile(filepath.Join(dir, identityFile), indented(identity))
}

var errConfigChanged = errors.New("demonstration settings changed")

var errSecretChanged = errors.New(secretFile + " changed since setup")

// rebindable refuses an operation on a change that demo rebind accepts; its
// text names that command with the directory.
type rebindable struct {
	cause error
	dir   string
}

func (e *rebindable) Error() string {
	return fmt.Sprintf("%v; refusing the operation (if you changed it, accept it with: demo rebind -dir %s)", e.cause, e.dir)
}

func (e *rebindable) Unwrap() error { return e.cause }

// checkDemo refuses dir unless it is the identified demonstration directory
// setup made, with the settings and service secret it last bound.
func checkDemo(dir string) error {
	if err := checkFiles(dir); err != nil {
		return err
	}
	identity, err := readIdentity(dir)
	if err != nil {
		return err
	}
	config, err := demoDigest(filepath.Join(dir, configFile))
	if err != nil {
		return err
	}
	secret, err := secretDigest(dir)
	if err != nil {
		return err
	}
	switch {
	case identity.Format != identityFormat || identity.Directory != dir:
		return fmt.Errorf("%s was made for %s, not this directory; refusing the operation", identityFile, identity.Directory)
	case identity.Config != config:
		return &rebindable{cause: classify(errConfigChanged, fmt.Errorf("%s changed since setup or the last demo key change", configFile)), dir: dir}
	case identity.SecretDigest != secret:
		return &rebindable{cause: errSecretChanged, dir: dir}
	}
	return nil
}

// linkedEntry refuses a demonstration directory entry that is a link.
type linkedEntry struct{ name string }

func (e *linkedEntry) Error() string {
	return fmt.Sprintf("demonstration entry %s must not be a link", e.name)
}

// checkFiles refuses dir when one of its entries is a link, whatever its
// name, or a demonstration file is a directory or another special file. The
// contents of archive belong to the gateway and are not checked.
func checkFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return &linkedEntry{name: entry.Name()}
		}
	}
	// These files belong to the demonstration directory; a link or directory may not stand in for one.
	names := append([]string{identityFile, lockFile, configFile, privateKeyFile, publicKeyFile, assertionKeyFile, assertionSetFile, signingFile, secretFile, databaseFile, confirmedFile, pendingFile, logFile(gatewayChild)}, keyFiles()...)
	for _, service := range fetchServices {
		names = append(names, logFile(service.name))
	}
	for _, name := range names {
		info, err := os.Lstat(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("demonstration file %s must be a regular file, not a link or directory", name)
		}
	}
	return nil
}

const maxIdentityBytes = 4096

// decodeIdentity reads the identity file at path into identity: one object of
// known members, nothing after it, and no more than maxIdentityBytes in all.
func decodeIdentity(path string, identity any) (err error) {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	data, err := io.ReadAll(io.LimitReader(file, maxIdentityBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxIdentityBytes {
		return fmt.Errorf("%s is larger than %d bytes", path, maxIdentityBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(identity); err != nil {
		return err
	}
	// A second value or trailing text means this is not the identity that setup wrote.
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("data after the identity")
	}
	return nil
}

// readIdentity reads dir's identity as setup wrote it.
func readIdentity(dir string) (demoIdentity, error) {
	var identity demoIdentity
	if _, err := os.Lstat(filepath.Join(dir, legacyConfig)); err == nil {
		return identity, errors.New("legacy Caddy demonstration configuration is unsupported; create a new native demonstration directory")
	} else if !errors.Is(err, os.ErrNotExist) {
		return identity, fmt.Errorf("checking for legacy Caddy configuration: %w", err)
	}
	path := filepath.Join(dir, identityFile)
	if _, err := os.Lstat(path); err != nil {
		return identity, fmt.Errorf("not an identified demonstration directory: %w", err)
	}
	if err := decodeIdentity(path, &identity); err != nil {
		return identity, fmt.Errorf("invalid demonstration identity: %w", err)
	}
	return identity, nil
}

var errNotRebinding = errors.New("demonstration directory identity differs")

// rebind is demo rebind: it accepts the settings and service secret now in
// the directory, after an operator changed them by hand or a key change
// stopped between its two writes. Only a directory setup made for this path
// is rebound; the old and new digests are printed.
func rebind(args []string) (err error) {
	dir, err := parse(flag.NewFlagSet("rebind", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if err := checkFiles(dir); err != nil {
		return err
	}
	lock, err := lockDemo(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	identity, err := readIdentity(dir)
	if err != nil {
		return err
	}
	if identity.Format != identityFormat || identity.Directory != dir {
		return classify(errNotRebinding, fmt.Errorf("%s was made for %s, not this directory; not rebinding", identityFile, identity.Directory))
	}
	if err := identifyDemo(dir); err != nil {
		return err
	}
	now, err := readIdentity(dir)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %s -> %s\n%s: %s -> %s\n", configFile, identity.Config, now.Config, secretFile, identity.SecretDigest, now.SecretDigest)
	return nil
}

var errDemoLock = errors.New("another demo command")

// lockDemo holds dir's operator lock, so two demo commands never rewrite its
// settings at once; a second one is refused at once. The caller closes it.
func lockDemo(dir string) (*os.File, error) {
	lock, err := lockEarlierDemo(filepath.Join(dir, lockFile))
	if err != nil {
		return nil, fmt.Errorf("%w is changing %s: %w", errDemoLock, dir, err)
	}
	return lock, nil
}

func checkEarlierDemo(dir string) error {
	for _, name := range []string{identityFile, configFile, legacySecret} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("earlier demo identity requires regular owned files")
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, legacyConfig)); err == nil {
		return errors.New("earlier Caddy state is not an identified native demo")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("checking for earlier Caddy state: %w", err)
	}
	var identity struct {
		Format    string `json:"format"`
		Directory string `json:"directory"`
		Config    string `json:"config_sha256"`
		Secret    string `json:"fixture_secret_sha256"`
	}
	if err := decodeIdentity(filepath.Join(dir, identityFile), &identity); err != nil {
		return fmt.Errorf("invalid earlier demo identity: %w", err)
	}
	config, err := demoDigest(filepath.Join(dir, configFile))
	if err != nil {
		return err
	}
	secret, err := demoDigest(filepath.Join(dir, legacySecret))
	if err != nil {
		return err
	}
	if identity.Format != "gateway-demo-1" || identity.Directory != dir || identity.Config != config || identity.Secret != secret {
		return errors.New("earlier demo binding does not match")
	}
	data, err := os.ReadFile(filepath.Join(dir, configFile))
	if err != nil {
		return err
	}
	var native struct {
		Version int `json:"version"`
	}
	// Only the native configuration format version 1 is read here; another version is refused.
	if json.Unmarshal(data, &native) != nil || native.Version != 1 {
		return errors.New("earlier configuration is not native version 1")
	}
	return nil
}
