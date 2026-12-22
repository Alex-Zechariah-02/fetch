// The blocked-accounts list of one API: read from the settings folder at
// start and replaced as a whole through the API's control listener. A
// replacement is written to the folder's file before it is in force, so a
// restart keeps every block. A blocked account is refused even with a valid
// token.

package guard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Alex-Zechariah-02/apiward/policy"
)

// setBlocked replaces the blocked list as a whole.
func (g *Guard) setBlocked(subjects []string) error {
	list, err := blockedSet(subjects)
	if err != nil {
		return err
	}
	g.blocked.Store(&list)
	return nil
}

// blockedSet checks subjects and returns them as a set.
func blockedSet(subjects []string) (map[string]bool, error) {
	if len(subjects) > maxBlocked {
		return nil, fmt.Errorf("at most %d blocked accounts", maxBlocked)
	}
	list := make(map[string]bool, len(subjects))
	for _, subject := range subjects {
		if !policy.IsSubjectID(subject) {
			return nil, errors.New("a blocked account ID is invalid")
		}
		list[subject] = true
	}
	return list, nil
}

// loadBlocked puts the blocked list of the file at path in force.
func (g *Guard) loadBlocked(path string) error {
	data, err := readFile(path, maxBlockedBytes)
	if err != nil {
		return err
	}
	subjects, err := decodeBlocked(data)
	if err != nil {
		return err
	}
	return g.setBlocked(subjects)
}

// decodeBlocked reads a blocked list: one JSON array of strings and nothing
// else. Its size is bounded by the caller and its count by setBlocked, not by
// the request-body bounds, which a list of maxBlocked IDs would exceed.
func decodeBlocked(data []byte) ([]string, error) {
	var subjects []string
	if err := json.Unmarshal(data, &subjects); err != nil {
		return nil, err
	}
	if subjects == nil {
		return nil, errors.New("the blocked list is not an array")
	}
	return subjects, nil
}

// Blocked serves PUT /blocked on the API's control listener (behind its
// secret): the body is the new list, a JSON array of account IDs. The list
// is written to the settings folder, then put in force, then recorded; a
// replacement whose record cannot be written answers 503 with the list in
// force, and repeating the PUT is safe.
func (g *Guard) Blocked(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBlockedBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		answer(w, http.StatusRequestEntityTooLarge, codeTooLarge)
		return
	}
	if err != nil {
		answer(w, http.StatusBadRequest, codeBadRequest)
		return
	}
	subjects, err := decodeBlocked(data)
	if err != nil {
		answer(w, http.StatusBadRequest, codeBadRequest)
		return
	}
	list, err := blockedSet(subjects)
	if err != nil {
		answer(w, http.StatusBadRequest, codeBadRequest)
		return
	}
	// One replacement at a time, so the file and the list in force agree.
	g.replacing.Lock()
	defer g.replacing.Unlock()
	if err := replaceFile(g.blockedPath, data); err != nil {
		answer(w, http.StatusServiceUnavailable, codeUnavailable)
		return
	}
	// The file holds the new list now; a failed sync answers 503 and the PUT is repeated.
	g.blocked.Store(&list)
	if err := syncDir(filepath.Dir(g.blockedPath)); err != nil {
		answer(w, http.StatusServiceUnavailable, codeUnavailable)
		return
	}
	if g.log.commit(r.Context(), &record{Kind: kindBlocked, API: g.api, Accounts: len(list)}) != nil {
		answer(w, http.StatusServiceUnavailable, codeUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// replaceFile replaces path with data: a private temporary file in the same
// folder, synced and renamed over path, so a crash leaves the old file or the
// new one, never a part of either. The temporary's name is fixed, so one a
// crash left is removed by the next replacement instead of piling up; callers
// hold g.replacing. The caller syncs the folder.
func replaceFile(path string, data []byte) error {
	temporary := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".new")
	if err := os.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// #nosec G304 -- beside the configured blocked list
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Chmod(0o600), file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(temporary))
	}
	if err := rename(temporary, path); err != nil {
		return errors.Join(err, os.Remove(temporary))
	}
	return nil
}

// syncDir makes a rename in dir durable. Windows cannot open a folder for a
// sync, so there it does nothing: rename writes a rename through itself, and a
// removal is on disk only once NTFS writes its log.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	// #nosec G304 -- the folder of the configured blocked list
	folder, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}
