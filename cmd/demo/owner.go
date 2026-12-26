// Which folders are this launcher's: demo up moves or deletes a folder beside
// its state only when the folder's identity names that state or, for one that
// a crash left without an identity, when it holds nothing but files that the
// launcher and its programs write.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

// earlierFormat names the layout of demo.json that earlier versions wrote.
const earlierFormat = "gateway-demo-1"

var errForeignState = errors.New("is not this demonstration's state")

// foreignFolder names the folder that stops a start before it changed anything.
type foreignFolder struct {
	dir   string
	cause error
}

func (e *foreignFolder) Error() string {
	return fmt.Sprintf("%s %v; nothing was moved or deleted; %v: %v", e.dir, errForeignState, errHalfMade, e.cause)
}

func (e *foreignFolder) Unwrap() []error { return []error{errForeignState, errHalfMade, e.cause} }

// checkBound refuses dir unless it is a whole deployment that this version or
// an earlier one made at state.
func checkBound(dir, state string) error {
	if err := checkFolder(dir); err != nil {
		return err
	}
	err := checkMade(dir, state)
	if err == nil {
		return nil
	}
	if earlier := checkEarlierDemo(dir, state); earlier != nil {
		return errors.Join(err, earlier)
	}
	return nil
}

// checkHalf is checkBound that also accepts a deployment whose creation a
// crash ended: the identity is written last, so such a folder has none.
func checkHalf(dir, state string) error {
	found, err := identified(dir)
	if err != nil {
		return err
	}
	if found {
		return checkBound(dir, state)
	}
	return checkNames(dir)
}

// checkRest refuses dir unless it is what a failed creation or an interrupted
// deletion left of a deployment made at state. Any file may be gone, so an
// identity that is still there only has to name state.
func checkRest(dir, state string) error {
	found, err := identified(dir)
	if err != nil {
		return err
	}
	if !found {
		return checkNames(dir)
	}
	var identity map[string]string
	if err := decodeRecord(filepath.Join(dir, identityFile), &identity); err != nil {
		return fmt.Errorf("invalid demonstration identity: %w", err)
	}
	if format := identity["format"]; format != identityFormat && format != earlierFormat || identity["directory"] != state {
		return fmt.Errorf("%s was made for %s, not %s", identityFile, identity["directory"], state)
	}
	return nil
}

// checkFolder refuses a link to a folder, which this launcher never makes.
func checkFolder(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	return nil
}

// identified reports whether the folder dir holds an identity, valid or not.
func identified(dir string) (bool, error) {
	if err := checkFolder(dir); err != nil {
		return false, err
	}
	return present(filepath.Join(dir, identityFile))
}

// present reports whether path names anything, a link included.
func present(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// checkNames refuses dir when anything in it, at any depth, is not named like
// a file or folder that the launcher, the gateway or a service writes.
func checkNames(dir string) error {
	folders, files := writtenNames()
	return checkWritten(dir, func(path string, folder bool) bool {
		if folder {
			return slices.Contains(folders, filepath.Base(path))
		}
		return slices.ContainsFunc(files, func(pattern string) bool { return matches(pattern, filepath.Base(path)) })
	})
}

// writtenNames are the folders, and the patterns of the files, in a deployment
// or a run folder.
func writtenNames() (folders, files []string) {
	folders = []string{"archive"}
	files = append([]string{
		configFile, privateKeyFile, publicKeyFile, assertionKeyFile, assertionSetFile, signingFile, secretFile, legacySecret,
		baselineFile, denyAllFile, lockFile, confirmedFile, pendingFile, guard.KeysFile, guard.BlockedFile,
		// The database with its journals and lock; the audit log with its reserves and rotated files.
		databaseFile + "*", "audit.*", "audit-*",
		// The key pairs of demo keys rotate.
		"fetch-*.pem",
		// Files that a crash left before their rename.
		".fetch-replace-*", ".new-*.tmp", ".identity-*.tmp", ".probe-*",
		// The identities of the log archives.
		".apiward-archive", ".fetch-archive",
		// The blocked list that a crash left before its rename.
		"." + guard.BlockedFile + ".new",
		logFile(gatewayChild), logFile(gatewayChild + ".previous"),
	}, keyFiles()...)
	// A crash can leave an identity or an archive's write test under a random number of 1 to 10 digits.
	for digits := 1; digits <= 10; digits++ {
		number := strings.Repeat("[0-9]", digits)
		files = append(files, ".apiward-archive."+number+".tmp", ".fetch-archive."+number+".tmp", ".probe."+number+".tmp")
	}
	for _, service := range resolved.services {
		folders = append(folders, service.name)
		files = append(files, logFile(service.name), logFile(service.name+".previous"), service.name+"-security*",
			// The write test of a log archive that a crash of an earlier version left.
			"."+guard.LogFile(service.name)+".probe")
	}
	return folders, files
}

// checkRun refuses the replacement of the run folder dir when it, or a folder
// that a stopped replacement left beside it, is not one that a run made. Every
// whole run folder holds the service secret and the signing settings; one that
// was being filled or deleted may lack them.
func checkRun(dir string) error {
	for _, path := range []string{dir, asideFolder(dir), stagedFolder(dir)} {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		_, secretErr := os.Stat(filepath.Join(path, secretFile))
		_, signingErr := os.Stat(filepath.Join(path, signingFile))
		cause := errors.Join(secretErr, signingErr)
		if cause != nil && path != dir {
			cause = checkNames(path)
		}
		if cause != nil {
			return &foreignFolder{dir: path, cause: cause}
		}
	}
	return nil
}

// checkEarlierDemo refuses dir unless an earlier version made it at state; it
// is never run or migrated, only replaced.
func checkEarlierDemo(dir, state string) error {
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
	if err := decodeRecord(filepath.Join(dir, identityFile), &identity); err != nil {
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
	if identity.Format != earlierFormat || identity.Directory != state || identity.Config != config || identity.Secret != secret {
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
