// The marker of a confirmed baseline in the deployment's folder: written once
// a launch confirmed the baseline, removed once the gateway runs on a restored
// database, and what spares the launches between them a sign-in.

package main

import (
	"errors"
	"os"
	"path/filepath"
)

// confirmedFile marks a deployment whose baseline the launcher confirmed, so
// later launches need no sign-in; without it, as after a restore, a launch
// reads the gateway's status to learn what is left.
const confirmedFile = "baseline.confirmed"

// baselineConfirmed reports whether a launch confirmed state's baseline.
func baselineConfirmed(state string) (bool, error) {
	_, err := os.Lstat(filepath.Join(state, confirmedFile))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// markConfirmed writes the marker so that it survives a power loss.
func markConfirmed(state string) error {
	// Durable before the caller deletes the earlier deployment, which a lost marker would bring back.
	if err := replaceFile(filepath.Join(state, confirmedFile), []byte("baseline policy confirmed by demo up\n")); err != nil {
		return err
	}
	return syncFolder(state)
}

// unmarkConfirmed removes the marker, so the next launch reads the status.
func unmarkConfirmed(state string) error {
	err := os.Remove(filepath.Join(state, confirmedFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
