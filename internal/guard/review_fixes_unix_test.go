// Regression test for Fetch Step 1 review finding R04 on Unix.

//go:build !windows

package guard

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOrdinaryCommitAfterLockReplacement(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, LogFile("orders"))
	l, err := openLog(t.Context(), path, logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	if err := l.commit(t.Context(), &record{Kind: kindHandled}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lockPath := path + ".lock"
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.commit(t.Context(), &record{Kind: kindHandled}); err == nil {
		t.Fatal("ordinary commit succeeded after lock replacement, want refusal")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("active file modified after lock replacement: len %d -> %d", len(before), len(after))
	}
}
