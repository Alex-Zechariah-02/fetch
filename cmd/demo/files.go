// Whole-file writes of the demo tool: new export and key files, and
// replaced operator files and folders; none leaves a partial result in place.

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// writeNewFile writes data whole beside path and links it into place: a new
// export or key file is never overwritten, only this user reads it (0600),
// and a command stopped while writing leaves no partial file at path.
func writeNewFile(path string, data []byte) (err error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".new-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() {
		err = errors.Join(err, os.Remove(temporary))
	}()
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Chmod(0o600), file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Link(temporary, path); err != nil {
		return err
	}
	return syncFolder(filepath.Dir(path))
}

// Operator updates replace a whole regular file. The temporary file is owned
// by this invocation; a failed write cannot leave a partially parsed key set.
func replaceOperatorFile(path string, data []byte) error {
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return errors.New("operator target must be an existing regular file")
	}
	return replaceFile(path, data)
}

// replaceFile renames data written whole beside path over path.
func replaceFile(path string, data []byte) (err error) {
	file, err := os.CreateTemp(filepath.Dir(path), ".fetch-replace-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	renamed := false
	defer func() {
		if !renamed {
			err = errors.Join(err, os.Remove(temporary))
		}
	}()
	// 0600 before any write, so the rename lands a file no other user can read.
	if err := file.Chmod(0o600); err != nil {
		return errors.Join(err, file.Close())
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	renamed = true
	return nil
}

// stagedFolder is the sibling name under which replaceFolder fills the new target.
func stagedFolder(target string) string {
	return filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".new")
}

// asideFolder is the sibling name under which replaceFolder keeps the old
// target until the new one is in place.
func asideFolder(target string) string {
	return filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".old")
}

// replaceFolder fills a staging folder beside target and swaps it into
// place. The old target stays until the swap succeeds; a run stopped between
// the two renames leaves the folder aside for the next run to restore. Two
// callers on one target at the same time are not safe.
func replaceFolder(target string, fill func(staged string) error) (err error) {
	parent := filepath.Dir(target)
	staging := stagedFolder(target)
	aside := asideFolder(target)

	if _, err := os.Lstat(aside); err == nil {
		if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
			// An earlier run crashed between the two renames: put its folder back.
			if err := os.Rename(aside, target); err != nil {
				return err
			}
		} else {
			// An earlier run crashed after the swap: the leftover goes away.
			if err := os.RemoveAll(aside); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	// Clear a staging folder an interrupted run left, then build into it.
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	if err := privateDirectory(staging); err != nil {
		return err
	}
	if err := fill(staging); err != nil {
		return errors.Join(err, os.RemoveAll(staging))
	}

	moved := false
	if _, err := os.Lstat(target); err == nil {
		if err := os.Rename(target, aside); err != nil {
			return errors.Join(err, os.RemoveAll(staging))
		}
		moved = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, os.RemoveAll(staging))
	}
	if err := os.Rename(staging, target); err != nil {
		if moved {
			err = errors.Join(err, os.Rename(aside, target))
		}
		return errors.Join(err, os.RemoveAll(staging))
	}
	if err := syncFolder(parent); err != nil {
		return err
	}

	info, statErr := os.Lstat(aside)
	switch {
	case errors.Is(statErr, os.ErrNotExist):
	case statErr != nil:
		return statErr
	case info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0:
		// A link, such as a junction: removing it removes only the link, never the folder it points to.
		if err := os.Remove(aside); err != nil {
			return fmt.Errorf("removing the previous %s: %w", aside, err)
		}
	default:
		if err := os.RemoveAll(aside); err != nil {
			return fmt.Errorf("removing the previous %s: %w", aside, err)
		}
	}
	return nil
}

// deletedFolder is the sibling name under which removeFolder deletes target.
func deletedFolder(target string) string {
	return filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".deleted")
}

// removeFolder deletes target by renaming it to a sibling name, syncing the
// parent folder, then removing the sibling: a stopped run leaves target
// whole or gone, never part deleted.
func removeFolder(target string) error {
	sibling := deletedFolder(target)

	// Clear a sibling an earlier stopped run left there.
	if err := os.RemoveAll(sibling); err != nil {
		return err
	}
	if err := os.Rename(target, sibling); err != nil {
		return err
	}
	if err := syncFolder(filepath.Dir(target)); err != nil {
		return err
	}
	return os.RemoveAll(sibling)
}
