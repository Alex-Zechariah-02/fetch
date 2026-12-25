// What demo itself writes into a folder that it replaces whole, such as a
// website or the certificates: a folder that holds anything else is refused.

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
)

var errForeignFolder = errors.New("holds something that this command did not write; nothing in it was changed, so move it away and run the command again")

// foreignFile names what in a folder this command did not write.
type foreignFile struct{ path string }

func (e *foreignFile) Error() string {
	return "it holds " + e.path + ", which this command does not write"
}

// checkWritten refuses dir when it is no folder or when own does not know a
// file or folder in it. own takes the path below dir.
func checkWritten(dir string, own func(path string, folder bool) bool) error {
	if err := checkFolder(dir); err != nil {
		return err
	}
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		below, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if (entry.IsDir() || entry.Type().IsRegular()) && own(below, entry.IsDir()) {
			return nil
		}
		return &foreignFile{path}
	})
}

// matches reports whether name fits pattern; a bad pattern fits nothing.
func matches(pattern, name string) bool {
	matched, err := filepath.Match(pattern, name)
	return err == nil && matched
}

// checkSwap refuses the replacement of target when it, or a folder that a
// stopped replacement left beside it, holds anything that own does not know.
func checkSwap(target string, own func(path string, folder bool) bool) error {
	for _, dir := range []string{target, asideFolder(target), stagedFolder(target)} {
		found, err := present(dir)
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		if err := checkWritten(dir, own); err != nil {
			return fmt.Errorf("%s %w: %w", dir, errForeignFolder, err)
		}
	}
	return nil
}

// checkWebsite refuses the replacement of the website target, also when the
// folder around it, which this command makes, is a link to another place.
func checkWebsite(target string) error {
	web := filepath.Dir(target)
	found, err := present(web)
	if err != nil {
		return err
	}
	if found {
		if err := checkFolder(web); err != nil {
			return err
		}
	}
	return checkSwap(target, builtWebsite)
}

// builtWebsite knows the files of a website build: the page and the assets,
// whose names end in the build's hash of eight characters.
func builtWebsite(path string, folder bool) bool {
	if folder {
		return path == "assets"
	}
	return path == "index.html" || slices.ContainsFunc(
		[]string{"js", "css", "js.gz", "css.gz", "svg", "webp", "woff2"},
		func(kind string) bool { return matches(filepath.Join("assets", "*-????????."+kind), path) })
}

// writtenCerts returns what knows the files that demo certs writes from folders.
func writtenCerts(folders map[string]map[string][]byte) func(path string, folder bool) bool {
	return func(path string, folder bool) bool {
		if folder {
			_, found := folders[path]
			return found
		}
		_, found := folders[filepath.Dir(path)][filepath.Base(path)]
		return found
	}
}
