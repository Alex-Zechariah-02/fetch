// The demo home folder of demo up: its default path in the user's data
// folder, the notice of an earlier default, and the lock each part of the
// folder holds for a whole run.

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// homeFolder is the absolute path of home or, when home is empty, of the
// default: EAT40005-demo in the user's data folder. It names an earlier
// default folder that still exists, so its state is not silently left behind.
func homeFolder(home string) (string, error) {
	if home != "" {
		return filepath.Abs(home)
	}
	data, err := dataFolder()
	if err != nil {
		return "", fmt.Errorf("no folder for the demonstration's state (%w): pass -home", err)
	}
	home = filepath.Join(data, "EAT40005-demo")
	warnEarlierDemo(home)
	return home, nil
}

func warnEarlierDemo(home string) {
	cache, err := os.UserCacheDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "finding the user cache folder: %v\n", err)
		return
	}
	if earlier := filepath.Join(cache, "EAT40005-demo"); earlier != home {
		if _, err := os.Stat(earlier); err == nil {
			fmt.Printf("An earlier demonstration is in %s; pass -home with that folder to use it.\n", earlier)
		} else if !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "checking %s: %v\n", earlier, err)
		}
	}
}

// dataFolder is where the user's application data lives: %LocalAppData% on
// Windows, ~/Library/Application Support on macOS, and $XDG_DATA_HOME or
// ~/.local/share elsewhere (XDG Base Directory). Unlike a cache folder,
// nothing purges it, and the state holds the policy database and audit log.
func dataFolder() (string, error) {
	switch runtime.GOOS {
	case "windows":
		// UserCacheDir is %LocalAppData% on Windows, which is local application data, never roamed.
		return os.UserCacheDir()
	case "darwin":
		return os.UserConfigDir()
	}
	// The XDG specification ignores a relative value.
	if data := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(data) {
		return data, nil
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(user, ".local", "share"), nil
}

// errHomeHeld refuses a demo up while another one holds a lock of the home.
var errHomeHeld = errors.New("another demo up runs")

// homeParts are the parts of the home folder a mode writes: the two roles
// write different programs and folders, so one host can run both roles in
// one home folder.
func homeParts(role string, alone bool) []string {
	switch {
	case role == "gateway":
		return []string{"gateway"}
	case role == "fetch" || alone:
		return []string{"fetch"}
	default:
		return []string{"gateway", "fetch"}
	}
}

// lockHome makes home (0700) and takes the .up-<part>.lock of each of parts
// through lockEarlierDemo; release closes every lock it holds. A second
// demo up on a part another run holds is refused at the start.
func lockHome(home string, parts []string) (release func() error, err error) {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, err
	}
	var locks []*os.File
	for _, part := range parts {
		lock, err := lockEarlierDemo(filepath.Join(home, ".up-"+part+".lock"))
		if err != nil {
			for _, held := range locks {
				err = errors.Join(err, held.Close())
			}
			return nil, fmt.Errorf("%s: %w: %w", home, errHomeHeld, err)
		}
		locks = append(locks, lock)
	}
	return func() error {
		var err error
		for _, lock := range locks {
			err = errors.Join(err, lock.Close())
		}
		return err
	}, nil
}
