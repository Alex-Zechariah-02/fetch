// Recovery of an interrupted key change: the pending operation written
// before the gateway settings is finished, or dropped with the key pair it
// made, before another key command runs.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
)

// pendingFile marks a key change that must finish before another key command.
const pendingFile = "keys.pending"

var errReloadUnconfirmed = errors.New("settings written; key reload was not confirmed, Accounts signing is unchanged; inspect /admin/keys before continuing")
var errLeftover = errors.New("could not delete its files")

// pending is the state needed to finish an interrupted key change.
type pending struct {
	Action  string `json:"action"`
	Kid     string `json:"kid"`
	Private string `json:"private"`
	Public  string `json:"public"`
	Config  string `json:"config"`
}

func checkBinding(dir string, identity demoIdentity) error {
	secret, err := secretDigest(dir)
	if err != nil {
		return err
	}
	switch {
	case identity.Format != identityFormat || identity.Directory != dir:
		return fmt.Errorf("%s was made for %s, not this directory; refusing the operation", identityFile, identity.Directory)
	case identity.SecretDigest != secret:
		return &rebindable{cause: errSecretChanged, dir: dir}
	}
	return nil
}

// writePair writes the key pair of a rotation to kid into dir.
func writePair(dir, kid string, private, public []byte) error {
	if err := writeNewFile(filepath.Join(dir, kid+"-key.pem"), private); err != nil {
		return err
	}
	return writeNewFile(filepath.Join(dir, kid+".pem"), public)
}

// discardPending drops operation, whose settings were not written, with the
// key pair of a rotation. A pair that the settings name stays.
func discardPending(dir string, operation pending) error {
	if operation.Action == "rotate" {
		named, err := reachedSettings(dir, operation)
		if err != nil {
			return err
		}
		if !named {
			if err := removeRetired(dir, operation.Kid, filepath.Join(dir, operation.Kid+".pem")); err != nil {
				return err
			}
		}
	}
	return removePending(dir, filepath.Join(dir, pendingFile))
}

// removePending removes path and makes the removal durable in dir.
func removePending(dir, path string) error {
	removeErr := os.Remove(path)
	syncErr := syncFolder(dir)
	return errors.Join(removeErr, syncErr)
}

func reachedSettings(dir string, operation pending) (bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, configFile))
	if err != nil {
		return false, err
	}
	var config struct {
		Gateway struct {
			JWT struct {
				Keys []trustedKey `json:"keys"`
			} `json:"jwt"`
		} `json:"gateway"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return false, err
	}
	found := false
	for _, key := range config.Gateway.JWT.Keys {
		if key.Kid == operation.Kid {
			found = true
			break
		}
	}
	switch operation.Action {
	case "rotate":
		return found, nil
	case "retire":
		return !found, nil
	default:
		return false, errors.New("unknown key action")
	}
}

// finishPending finishes operation's reload and Accounts-side change, then
// removes its marker.
func finishPending(dir string, admin *adminClient, operation pending) error {
	if err := identifyDemo(dir); err != nil {
		return fmt.Errorf("settings written but not bound; check them and run demo rebind -dir %s: %w", dir, err)
	}
	if _, _, err := admin.send("POST", "/admin/keys/reload", nil, mutationHeaders(""), http.StatusOK); err != nil {
		return fmt.Errorf("%w: %w", errReloadUnconfirmed, err)
	}
	switch operation.Action {
	case "rotate":
		if err := replaceOperatorFile(filepath.Join(dir, signingFile), signingSettings(operation.Kid, operation.Private)); err != nil {
			return fmt.Errorf("gateway trusts new key but Accounts did not switch: %w", err)
		}
	case "retire":
		if err := removeRetired(dir, operation.Kid, operation.Public); err != nil {
			return fmt.Errorf("gateway reloaded without key %s, but %w: %w", operation.Kid, errLeftover, err)
		}
	default:
		return errors.New("unknown key action")
	}
	return removePending(dir, filepath.Join(dir, pendingFile))
}
