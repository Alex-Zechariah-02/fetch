// Signing key rotation and retirement through Fetch Accounts and the Admin
// API, with a warning before retiring a key that recently verified a token.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// maxTrusted mirrors the gateway's limit on gateway.jwt.keys (APIWard's
// pipeline.MaxKeys, internal/pipeline/keys.go there); a 65th key written to the settings
// would make the reload and every later start refuse them, so the demo
// refuses first.
const maxTrusted = 64

var errKeysChoice = choice("keys")

var errKidRequired = errors.New("-kid is required")

var errKeyEntry = errors.New("invalid trusted key entry")

var errKeyLimit = fmt.Errorf("the gateway trusts at most %d keys: retire one before rotating", maxTrusted)

var errRecovery = errors.New("the requested command did not run")

var errUnknownKey = errors.New("that key is not configured")

type pendingMismatch struct {
	dir string
}

func (e *pendingMismatch) Error() string {
	return fmt.Sprintf("%s does not match %s; inspect the interruption and accept the settings with: demo rebind -dir %s; delete %s after the rebind", pendingFile, configFile, e.dir, pendingFile)
}

func keys(args []string) error {
	if len(args) == 0 || !slices.Contains(actions("keys"), args[0]) {
		return errKeysChoice
	}
	set := flag.NewFlagSet("keys "+args[0], flag.ContinueOnError)
	var kid string
	if args[0] == "retire" {
		set.StringVar(&kid, "kid", "", "old key ID")
	}
	dir, err := parse(set, args[1:])
	if err != nil {
		return err
	}
	if args[0] == "retire" && kid == "" {
		return errKidRequired
	}
	admin, err := operatorSession(dir)
	if err != nil {
		return err
	}
	defer admin.signOut(os.Stderr)
	if args[0] == "retire" {
		warnKeyUse(admin, kid, time.Now())
	}
	selected, err := changeKeys(dir, admin, args[0], kid)
	if err == nil {
		fmt.Printf("keys %s complete; key %s\n", args[0], selected)
	}
	return err
}

// changeKeys rotates or retires an Accounts key under dir's operator lock.
// A retired key's files that rotate made are deleted once the gateway's
// reload is confirmed.
func changeKeys(dir string, admin *adminClient, action, kid string) (selected string, err error) {
	if err := checkFiles(dir); err != nil {
		return "", err
	}
	lock, err := lockDemo(dir)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	pendingPath := filepath.Join(dir, pendingFile)
	var operation pending
	if _, err := os.Lstat(pendingPath); err == nil {
		if err := decodeRecord(pendingPath, &operation); err != nil {
			return "", fmt.Errorf("invalid pending key operation: %w", err)
		}
		identity, err := readIdentity(dir)
		if err != nil {
			return "", err
		}
		digest, err := demoDigest(filepath.Join(dir, configFile))
		if err != nil {
			return "", err
		}
		finishing := digest == operation.Config
		if finishing && digest == identity.Config {
			// A rebound identity has the operation digest too, so the key list decides.
			reached, err := reachedSettings(dir, operation)
			if err != nil {
				return "", err
			}
			finishing = reached
		}
		if finishing {
			if err := checkBinding(dir, identity); err != nil {
				return "", err
			}
			if err := finishPending(dir, admin, operation); err != nil {
				return "", err
			}
			return "", fmt.Errorf("interrupted keys %s of key %s is now complete; %w, so run it again", operation.Action, operation.Kid, errRecovery)
		}
		if digest != identity.Config {
			return "", &pendingMismatch{dir: dir}
		}
		if err := discardPending(dir, operation); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := checkDemo(dir); err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(dir, signingFile))
	if err != nil {
		return "", err
	}
	var signing struct {
		Kid            string `json:"kid"`
		PrivateKeyFile string `json:"private_key_file"`
	}
	if json.Unmarshal(data, &signing) != nil || signing.Kid == "" {
		return "", errors.New("invalid Accounts settings")
	}
	data, err = os.ReadFile(filepath.Join(dir, configFile))
	if err != nil {
		return "", err
	}
	var config map[string]any
	if json.Unmarshal(data, &config) != nil {
		return "", errors.New("invalid gateway settings")
	}
	gateway, ok := config["gateway"].(map[string]any)
	if !ok {
		return "", errors.New("missing gateway settings")
	}
	jwt, ok := gateway["jwt"].(map[string]any)
	if !ok {
		return "", errors.New("missing JWT settings")
	}
	trusted, ok := jwt["keys"].([]any)
	if !ok {
		return "", errors.New("missing trusted keys")
	}
	newPrivate, retired := "", ""
	var private, public []byte
	switch action {
	case "rotate":
		if len(trusted) >= maxTrusted {
			return "", errKeyLimit
		}
		// The stamp names the rotation and eight random hex digits keep two in the same second apart.
		kid = "fetch-" + time.Now().UTC().Format("20060102T150405") + "-" + newKey()[:8]
		private, public, err = signingKeys()
		if err != nil {
			return "", err
		}
		newPrivate = filepath.Join(dir, kid+"-key.pem")
		trusted = append(trusted, map[string]any{"kid": kid, "public_key_file": filepath.Join(dir, kid+".pem")})
	case "retire":
		if kid == signing.Kid {
			return "", errors.New("cannot retire the current Accounts signing key")
		}
		kept, found := []any{}, false
		for _, value := range trusted {
			entry, ok := value.(map[string]any)
			if !ok {
				return "", errKeyEntry
			}
			if entry["kid"] == kid {
				found = true
				retired, ok = entry["public_key_file"].(string)
				if !ok {
					return "", errKeyEntry
				}
			} else {
				kept = append(kept, value)
			}
		}
		if !found {
			return "", errUnknownKey
		}
		trusted = kept
	default:
		return "", errors.New("unknown key action")
	}
	jwt["keys"] = trusted
	settings := indented(config)
	sum := sha256.Sum256(settings)
	operation = pending{Action: action, Kid: kid, Private: newPrivate, Public: retired, Config: hex.EncodeToString(sum[:])}
	if err := writeNewFile(pendingPath, indented(operation)); err != nil {
		return "", err
	}
	if action == "rotate" {
		// After the marker, which names the pair to the next command if this one stops here.
		if err := writePair(dir, kid, private, public); err != nil {
			return "", errors.Join(err, discardPending(dir, operation))
		}
	}
	if err := replaceOperatorFile(filepath.Join(dir, configFile), settings); err != nil {
		return "", errors.Join(err, discardPending(dir, operation))
	}
	if err := finishPending(dir, admin, operation); err != nil {
		return "", err
	}
	return kid, nil
}

// removeRetired deletes the key pair rotate wrote for kid, which the
// settings named at public. The pair setup made, and any file outside dir,
// stays and is named instead: it may serve another purpose.
func removeRetired(dir, kid, public string) error {
	if public != filepath.Join(dir, kid+".pem") {
		fmt.Printf("retired key %s; its files were not made by keys rotate and stay: %s\n", kid, public)
		return nil
	}
	var failed error
	for _, path := range []string{filepath.Join(dir, kid+"-key.pem"), public} {
		info, err := os.Lstat(path)
		if err == nil && !info.Mode().IsRegular() {
			err = fmt.Errorf("%s: retired key file must be a regular file", path)
		}
		if err == nil {
			err = os.Remove(path)
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		fmt.Println("deleted", path)
	}
	return failed
}

// recentKeyUse is how recently a key must have verified a token for retiring
// it to warrant a warning: the Accounts token lifetime, since a key used
// within it may still have live tokens.
const recentKeyUse = maxTokenTTL

// warnKeyUse warns, without stopping the retirement, when the gateway
// verified a token with the key recently: tokens it signed stop working once
// it is retired. A failed read is reported, not treated as "unused".
func warnKeyUse(admin *adminClient, kid string, now time.Time) {
	_, body, err := admin.send("GET", "/admin/keys", nil, nil, http.StatusOK)
	var keys struct {
		Items []keyUse `json:"items"`
	}
	if err == nil {
		err = json.Unmarshal(body, &keys)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not read when key %s was last used: %v\n", kid, err)
		return
	}
	if message := keyUseWarning(keys.Items, kid, now); message != "" {
		fmt.Fprintln(os.Stderr, message)
	}
}

// keyUse is the part of a trusted key's report that the warning reads.
type keyUse struct {
	Kid            string     `json:"kid"`
	LastVerifiedAt *time.Time `json:"last_verified_at"`
}

// keyUseWarning words the warning for kid, or returns "" when the key has not
// verified a token within recentKeyUse.
func keyUseWarning(items []keyUse, kid string, now time.Time) string {
	for _, item := range items {
		if item.Kid != kid || item.LastVerifiedAt == nil || now.Sub(*item.LastVerifiedAt) > recentKeyUse {
			continue
		}
		ago := max(now.Sub(*item.LastVerifiedAt).Round(time.Second), 0)
		return fmt.Sprintf("warning: key %s verified a token %s ago; tokens it signed will be refused once it is retired", kid, ago)
	}
	return ""
}
