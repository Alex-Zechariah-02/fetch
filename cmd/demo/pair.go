// The key pair that keys rotate makes: its generated key ID, its two files, and
// their deletion, which spares each file that the pending record does not prove.

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// lostPair refuses to finish a rotation whose key file at path is gone or was
// replaced, and names both ways on.
type lostPair struct{ path, kid, dir string }

func (e *lostPair) Error() string {
	return fmt.Sprintf("the rotation to key %s cannot finish: %s is missing or was replaced; put it back and run the command again, or take the key out of %s, run demo rebind -dir %s and then demo keys rotate -dir %s", e.kid, e.path, configFile, e.dir, e.dir)
}

// blockedFile names the way on from a file at path, a name of a key file, that
// a key command can neither check nor delete.
type blockedFile struct {
	path  string
	cause error
}

func (e *blockedFile) Error() string {
	return fmt.Sprintf("cannot check or delete the key file %s; move it away and run the command again: %v", e.path, e.cause)
}

func (e *blockedFile) Unwrap() error { return e.cause }

// newFile is the form of the temporary names that writeNewFile takes.
var newFile = regexp.MustCompile(`^\.new-[0-9]+\.tmp$`)

// rotatedKid is the form of the key IDs that newKid makes.
var rotatedKid = regexp.MustCompile(`^fetch-[0-9]{8}T[0-9]{6}-[0-9a-f]{8}$`)

// newKid names the key of a rotation.
func newKid() string {
	// The stamp names the rotation and eight random hex digits keep two in the same second apart.
	return "fetch-" + time.Now().UTC().Format("20060102T150405") + "-" + newKey()[:8]
}

// pairFiles are the files of the pair that a rotation to kid makes in dir.
func pairFiles(dir, kid string) (private, public string) {
	return filepath.Join(dir, kid+"-key.pem"), filepath.Join(dir, kid+".pem")
}

// writePair writes the key pair of a rotation to kid into dir.
func writePair(dir, kid string, private, public []byte) error {
	privateFile, publicFile := pairFiles(dir, kid)
	if err := writeNewFile(privateFile, private); err != nil {
		return err
	}
	return writeNewFile(publicFile, public)
}

// keyDigest is the digest of the key file at path, or "" when there is no
// regular file, which then proves nothing about a later one.
func keyDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
		return "", nil
	}
	var digest string
	if err == nil {
		digest, err = demoDigest(path)
	}
	if err != nil {
		return "", &blockedFile{path, err}
	}
	return digest, nil
}

// checkPair refuses to finish a rotation without the pair that it made: the
// gateway or Accounts would load a missing or foreign key. A record of an
// earlier version proves no content, so there both files only have to exist.
func checkPair(dir string, operation pending) error {
	private, public := pairFiles(dir, operation.Kid)
	for _, file := range []struct{ path, digest string }{
		{private, operation.PrivateDigest},
		{public, operation.PublicDigest},
	} {
		digest, err := keyDigest(file.path)
		if err != nil {
			return err
		}
		if digest == "" || file.digest != "" && digest != file.digest {
			return &lostPair{file.path, operation.Kid, dir}
		}
	}
	return nil
}

// clearTemporary deletes the temporary files that a stopped writeNewFile left
// in dir and whose content operation proves. It names the others, which can
// hold a part of a private key, and leaves them to the operator.
func clearTemporary(dir string, operation pending, say func(line string)) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var failed error
	for _, entry := range entries {
		if !newFile.MatchString(entry.Name()) || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		digest, err := demoDigest(path)
		if err == nil && digest != operation.PrivateDigest && digest != operation.PublicDigest {
			say("kept " + path + ": a stopped command left it and it can hold a private key; delete it yourself when no demo command runs")
			continue
		}
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil {
			failed = errors.Join(failed, &blockedFile{path, err})
			continue
		}
		say("deleted " + path)
	}
	return failed
}

// recordPair adds the digests of the pair of a key to retire, as its files are
// now, so a file that changes before its deletion stays. The files count only when
// the public one is the public half of the private one: another file can have taken
// either name since the rotation.
func (operation *pending) recordPair(dir string) (err error) {
	if !operation.ownsPair(dir) {
		return nil
	}
	private, public := pairFiles(dir, operation.Kid)
	trusted, err := keyDigest(public)
	if err != nil {
		return err
	}
	digest, err := keyDigest(private)
	if err != nil || digest == "" {
		return err
	}
	// keys rotate writes the public file in the form that publicHalf gives.
	half, err := publicHalf(private)
	var unread *os.PathError
	switch {
	case errors.As(err, &unread):
		return &blockedFile{private, err}
	case err == nil && hexDigest(half) == trusted:
		operation.PrivateDigest, operation.PublicDigest = digest, trusted
	}
	// Any other two files are not proven to be the pair: without a digest removePair names each one and keeps it.
	return nil
}

// ownsPair reports whether operation's key and public file are of the form
// that keys rotate makes in dir.
func (operation pending) ownsPair(dir string) bool {
	_, public := pairFiles(dir, operation.Kid)
	return rotatedKid.MatchString(operation.Kid) && operation.Public == public
}

// removeRetired deletes the key pair of a retired key, which the settings
// named at operation.Public. A pair that keys rotate did not make stays and is
// named instead: it may serve another purpose.
func removeRetired(dir string, operation pending, say func(line string)) error {
	if !operation.ownsPair(dir) {
		say(fmt.Sprintf("retired key %s; its files were not made by keys rotate and stay: %s", operation.Kid, operation.Public))
		return nil
	}
	return removePair(dir, operation, say)
}

// removePair deletes the files of operation's pair whose content has the
// digest that operation recorded; it names every other file, which stays. The
// pair that Accounts signs with stays too, also when the gateway no longer
// trusts it, as after a restored settings file.
func removePair(dir string, operation pending, say func(line string)) error {
	current, err := accountsKey(dir)
	if err != nil {
		return err
	}
	if current == operation.Kid {
		say(fmt.Sprintf("kept the files of key %s: %s signs with it, but %s does not trust it; make a trusted key with: demo keys rotate -dir %s", current, signingFile, configFile, dir))
		return nil
	}
	private, public := pairFiles(dir, operation.Kid)
	var failed error
	for _, file := range []struct{ path, digest string }{
		{private, operation.PrivateDigest},
		{public, operation.PublicDigest},
	} {
		info, err := os.Lstat(file.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && !info.Mode().IsRegular() {
			err = errors.New("not a regular file")
		}
		var digest string
		if err == nil {
			digest, err = demoDigest(file.path)
		}
		if err == nil && digest != file.digest {
			say(fmt.Sprintf("kept %s: %s does not prove that it belongs to key %s; delete it yourself if nothing uses it", file.path, pendingFile, operation.Kid))
			continue
		}
		if err == nil {
			err = os.Remove(file.path)
		}
		if err != nil {
			failed = errors.Join(failed, &blockedFile{file.path, err})
			continue
		}
		say("deleted " + file.path)
	}
	return failed
}
