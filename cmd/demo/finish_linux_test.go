// A key file that this user cannot read stops a key command with the way on.

package main

import (
	"errors"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
)

func TestUnreadableKeyFileNamesTheWayOn(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"rotate", "retire"} {
		dir := operatorTestState(t)
		private, _ := pairFiles(dir, stoppedKid)
		kid := "unknown"
		if action == "rotate" {
			stoppedRotation(t, dir, stoppedKid)
		} else {
			trustOld(t, dir)
			kid = stoppedKid
			if err := os.WriteFile(private, []byte("private"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(private, 0); err != nil {
			t.Fatal(err)
		}
		var status atomic.Int32
		status.Store(http.StatusOK)
		_, err := changeKeys(dir, reloads(t, &status), "retire", kid)
		var blocked *blockedFile
		if !errors.As(err, &blocked) || blocked.path != private || !errors.Is(err, os.ErrPermission) {
			t.Errorf("%s with an unreadable private file: %v", action, err)
		}
	}
}
