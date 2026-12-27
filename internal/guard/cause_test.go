// A log or archive folder that fails is reported with its cause, once per change.

package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Serial: captureStderr swaps the process's os.Stderr.
func TestArchiveFailureNamesItsCause(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "archive")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := newArchiver(newLog(filepath.Join(dir, LogFile("orders")), logSettings(Storage{})), Storage{Archive: blocked})
	cause := r.probe(t.Context())
	if cause == nil {
		t.Fatal("a file passed the probe of an archive folder")
	}
	output := captureStderr(t, func() {
		for range 2 {
			r.pass(t.Context())
		}
	})
	want := "unavailable; rotated files are compressed in the log folder: " + cause.Error()
	if strings.Count(output, want) != 1 {
		t.Fatalf("two passes reported %q, want once %q", output, want)
	}
}

// Serial: captureStderr swaps the process's os.Stderr.
func TestFullFolderReportsAFailedListingOnce(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "logs")
	l := newLog(filepath.Join(folder, LogFile("orders")), logSettings(Storage{Refuse: true}))
	for range 2 {
		if err := os.WriteFile(folder, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		l.moveHealth(healthWriting, healthFull)
		_, cause := l.folderFull()
		if cause == nil {
			t.Fatal("a file was listed as the log folder")
		}
		output := captureStderr(t, func() {
			for range 3 {
				retryNow(l)
				if l.ready() {
					t.Error("a folder that cannot be listed was taken as one with room")
				}
			}
		})
		if strings.Count(output, cause.Error()) != 1 {
			t.Fatalf("three tries reported %q, want once %q", output, cause)
		}
		if err := os.Remove(folder); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		retryNow(l)
		if !l.ready() {
			t.Fatal("an empty folder was taken as full")
		}
		if err := os.Remove(folder); err != nil {
			t.Fatal(err)
		}
	}
}
