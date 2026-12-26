// Whether a website's npm packages are the ones that its lockfile names.

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// lockedPackage is what a lockfile says of one package. An optional package
// can be absent: npm leaves out those of other platforms.
type lockedPackage struct {
	Version   string `json:"version"`
	Resolved  string `json:"resolved"`
	Integrity string `json:"integrity"`
	Optional  bool   `json:"optional"`
}

func lockedPackages(file string) (map[string]lockedPackage, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var lock struct {
		Packages map[string]lockedPackage `json:"packages"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return nil, err
	}
	delete(lock.Packages, "") // the website itself, which npm does not record as installed
	return lock.Packages, nil
}

// installed reports whether folder holds a finished npm install of its
// lockfile: npm writes node_modules/.package-lock.json, the packages it
// installed, only once an install completes. The contents decide, because a
// copied checkout can hold a new lockfile with an old file time.
func installed(folder string) bool {
	record, err := lockedPackages(filepath.Join(folder, "node_modules", ".package-lock.json"))
	if err != nil {
		return false
	}
	lock, err := lockedPackages(filepath.Join(folder, "package-lock.json"))
	if err != nil {
		return false
	}
	for name, want := range lock {
		have, found := record[name]
		if found && have != want || !found && !want.Optional {
			return false
		}
	}
	for name := range record {
		if _, found := lock[name]; !found {
			return false
		}
	}
	return true
}
