// The replacement of a deployment by demo up -fresh: the earlier state waits
// beside the new one, goes once the new deployment is complete, and comes back
// when the start ends before that. The folders alone hold the progress, so the
// next start settles what a crash left.

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// printLine tells the user of a step of the replacement.
func printLine(line string) {
	fmt.Println(line)
}

// earlierState is where state's earlier deployment waits.
func earlierState(state string) string {
	return filepath.Join(filepath.Dir(state), "."+filepath.Base(state)+".earlier")
}

// failedState is where a deployment that was never completed goes, so its logs
// stay readable. The next one replaces it.
func failedState(state string) string {
	return filepath.Join(filepath.Dir(state), "."+filepath.Base(state)+".failed")
}

// setAside moves an earlier demonstration directory aside, after checking it
// is one.
func setAside(state string) (err error) {
	info, statErr := os.Lstat(state)
	if errors.Is(statErr, os.ErrNotExist) {
		return nil
	}
	if statErr != nil {
		return statErr
	}
	if !info.IsDir() {
		return fmt.Errorf("not replacing %s: it is not a folder", state)
	}
	lock, err := lockDemo(state)
	if err != nil {
		return err
	}
	checkErr := checkDemo(state)
	if checkErr != nil {
		// Earlier native state is never run or migrated. An explicit -fresh
		// may replace it only when its original directory/file binding holds.
		if oldErr := checkEarlierDemo(state); oldErr != nil {
			checkErr = fmt.Errorf("not replacing %s; %w: %w", state, errHalfMade, errors.Join(checkErr, oldErr))
		} else {
			checkErr = nil
		}
	}
	// Windows cannot rename a folder while a file in it is open.
	if err := errors.Join(checkErr, lock.Close()); err != nil {
		return err
	}
	if err := os.Rename(state, earlierState(state)); err != nil {
		return err
	}
	return syncFolder(filepath.Dir(state))
}

// removeEarlier deletes the earlier deployment, if one waits, once state's own
// deployment is complete.
func removeEarlier(state string, say func(line string)) error {
	earlier := earlierState(state)
	if _, err := os.Lstat(earlier); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := removeFolder(earlier); err != nil {
		return fmt.Errorf("deleting the earlier demonstration state, which can hold private keys; the next start tries again: %w", err)
	}
	say("Deleted the earlier demonstration state.")
	return nil
}

// finishDeletion deletes what an interrupted deletion of an earlier deployment
// left: under the name of the folder that waits, or under state's own, which
// earlier versions of the launcher used. A folder that cannot go is named and
// does not stop the start, which never uses it.
func finishDeletion(state string, say func(line string)) {
	for _, target := range []string{earlierState(state), state} {
		left := deletedFolder(target)
		_, err := os.Lstat(left)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = os.RemoveAll(left)
		}
		if err != nil {
			say(fmt.Sprintf("Could not delete %s, the rest of an earlier demonstration state, which can hold private keys; the next start tries again: %v", left, err))
			continue
		}
		say("Deleted " + left + ", the rest of an earlier demonstration state.")
	}
}

// nameFailed tells the user of a deployment that was never completed, because
// its folder stays until the user deletes it or the next one replaces it.
func nameFailed(state string, say func(line string)) error {
	failed := failedState(state)
	if _, err := os.Lstat(failed); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	say("A new deployment was not completed; its files and logs are in " + failed + ". The folder can hold private keys: delete it when you no longer need the logs.")
	return nil
}

// settle ends what an earlier start left open: a replacement, then a deletion.
// It names a folder that it could not delete and the folder of a deployment
// that was not completed. No program may run on state.
func settle(state string, say func(line string)) error {
	err := settleEarlier(state, say)
	if err == nil {
		finishDeletion(state, say)
	}
	return errors.Join(err, nameFailed(state, say))
}

// settleEarlier ends an open replacement. The marker of a confirmed baseline
// tells a complete new deployment, which stays; otherwise the earlier one
// comes back.
func settleEarlier(state string, say func(line string)) error {
	earlier := earlierState(state)
	if _, err := os.Lstat(earlier); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	complete, err := baselineConfirmed(state)
	if err != nil {
		return err
	}
	if complete {
		return removeEarlier(state, say)
	}
	if _, err := os.Lstat(state); err == nil {
		failed := failedState(state)
		if err := os.RemoveAll(failed); err != nil {
			return err
		}
		if err := os.Rename(state, failed); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(earlier, state); err != nil {
		return err
	}
	say("The earlier demonstration state is back in " + state + ".")
	return syncFolder(filepath.Dir(state))
}
