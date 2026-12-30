// The opening of the log: an API starts without a log that it cannot open yet, tries
// again each second and goes on in the file that it finds.

package guard

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// openTest opens the log at path, whose first attempt must end as open says.
func openTest(t *testing.T, path string, cfg logConfig, open bool) *securityLog {
	t.Helper()
	l, err := openLog(t.Context(), path, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if l.unavailable() == open {
		l.close()
		t.Fatalf("the log is open: %t, want %t (%v)", !open, open, l.openError())
	}
	return l
}

func makeFolder(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestOpeningRecovers(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing folder", "file that does not open"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "log")
				var broken atomic.Bool
				cfg := logSettings(Storage{})
				cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
					if broken.Load() {
						return nil, errors.New("test: open failed")
					}
					return os.OpenFile(name, flag, perm)
				}
				mend := func() { makeFolder(t, dir) }
				if name != "missing folder" {
					makeFolder(t, dir)
					broken.Store(true)
					mend = func() { broken.Store(false) }
				}
				l := openTest(t, filepath.Join(dir, LogFile("orders")), cfg, false)
				defer l.close()
				l.note(&record{Kind: kindHandled})
				if err := admit(l, "GET"); err == nil {
					t.Error("a request was admitted without a log")
				}
				synctest.Sleep(3*retryEvery + retryEvery/2)
				if !l.unavailable() || l.openError() == nil {
					t.Error("the log is open before anything changed")
				}
				l.note(&record{Kind: kindHandled})
				mend()
				synctest.Sleep(retryEvery/2 - 1)
				if !l.unavailable() {
					t.Error("the log opened between two attempts")
				}
				synctest.Sleep(1)
				if err := l.openError(); l.unavailable() || err != nil {
					t.Errorf("the log is not open after the next attempt: %v", err)
				}
				if err := admit(l, "GET"); err != nil {
					t.Error(err)
				}
				l.close()
				if err := l.result(); err != nil {
					t.Error(err)
				}
				if got, want := kindsOf(records(t, dir)), []kind{kindHandled, kindHandled, kindAdmitted}; !slices.Equal(got, want) {
					t.Errorf("the log holds %v, want %v", got, want)
				}
			})
		})
	}
}

// An attempt takes longer than the pause, which starts only when it has returned.
func TestAttemptsDoNotOverlap(t *testing.T) {
	t.Parallel()
	const lasts = 1200 * time.Millisecond
	for name, down := range map[string]bool{"opening": false, "down with traffic": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var broken atomic.Bool
				var starts []time.Time // only read while no attempt runs
				cfg := logSettings(Storage{})
				cfg.openFile = func(name string, flag int, perm os.FileMode) (*os.File, error) {
					if !broken.Load() {
						return os.OpenFile(name, flag, perm)
					}
					starts = append(starts, time.Now())
					<-time.After(lasts)
					return nil, errors.New("test: open failed")
				}
				cfg.syncFile = func(file *os.File) error {
					if broken.Load() {
						return errors.New("test: sync failed")
					}
					return syncActive(file)
				}
				broken.Store(!down)
				l := openTest(t, filepath.Join(t.TempDir(), LogFile("orders")), cfg, down)
				defer l.close()
				defer broken.Store(false)
				var failed time.Time
				if down {
					// Between two looks of the writer's timer.
					synctest.Sleep(300 * time.Millisecond)
					failed = time.Now()
					broken.Store(true)
				}
				for range 100 {
					l.note(&record{Kind: kindRejected})
					synctest.Sleep(100 * time.Millisecond)
				}
				if len(starts) < 4 {
					t.Fatalf("%d attempts in 10 s", len(starts))
				}
				if down && starts[0].Sub(failed) != retryEvery {
					t.Errorf("the first attempt came %v after the failure, want %v", starts[0].Sub(failed), retryEvery)
				}
				for i, start := range starts[1:] {
					if gap := start.Sub(starts[i]); gap != lasts+retryEvery {
						t.Errorf("attempt %d started %v after the one before it, want %v", i+1, gap, lasts+retryEvery)
					}
				}
			})
		})
	}
}

// What the file held before the start can be unsynced. A file that fails its first
// sync, or that another program changes meanwhile, is replaced and named.
func TestFailedFirstSyncReplaces(t *testing.T) {
	t.Parallel()
	whole := string(appendRecord(nil, &record{Seq: 1, Kind: kindAdmitted}))
	const torn = `{"seq":2,"kind":"request.adm`
	for name, tc := range map[string]struct {
		before  string
		changed bool // the sync works, and the file grows during it
	}{
		"whole file":   {before: whole},
		"torn record":  {before: whole + torn},
		"file changed": {before: whole, changed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), LogFile("orders"))
				if err := os.WriteFile(path, []byte(tc.before), 0o600); err != nil {
					t.Fatal(err)
				}
				first := true
				cfg := logSettings(Storage{})
				cfg.syncFile = func(file *os.File) error {
					if !first {
						return syncActive(file)
					}
					first = false
					if tc.changed {
						return errors.Join(syncActive(file), os.WriteFile(path, []byte(tc.before+whole), 0o600))
					}
					return errors.New("test: sync failed")
				}
				l := openTest(t, path, cfg, false)
				defer l.close()
				synctest.Sleep(retryEvery)
				if l.unavailable() {
					t.Fatal("the file was not replaced")
				}
				got := fileRecords(t, l.path)
				if len(got) != 1 || got[0].Kind != kindRecovered || got[0].Reason != "sync_failed" || got[0].File != rotatedName(t, l) || got[0].Offset != int64(len(tc.before)) {
					t.Errorf("the replacement holds %+v, want one record that names %s at %d", got, rotatedName(t, l), len(tc.before))
				}
			})
		})
	}
}

func TestLaterOwnerIsAConflict(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "log")
		path := filepath.Join(dir, LogFile("orders"))
		l := openTest(t, path, logSettings(Storage{}), false)
		defer l.close()
		l.note(&record{Kind: kindHandled})
		makeFolder(t, dir)
		other, err := securitylog.Own(path)
		if err != nil {
			t.Fatal(err)
		}
		theirs := string(appendRecord(nil, &record{Seq: 1, Kind: kindAdmitted}))
		if err := os.WriteFile(path, []byte(theirs), 0o600); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(3 * retryEvery)
		if state := l.currentHealth(); state != healthConflict || !errors.Is(l.openError(), securitylog.ErrHeld) {
			t.Errorf("state %d for %v, want a conflict with the other owner", state, l.openError())
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != theirs {
			t.Errorf("the other owner's file holds %q (%v)", got, err)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
			t.Errorf("the other owner's folder holds %v (%v), want its file and its lock", entries, err)
		}
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}
		synctest.Sleep(retryEvery)
		if l.unavailable() {
			t.Errorf("the log is not open without the other owner: %v", l.openError())
		}
		l.close()
		if got, want := kindsOf(records(t, dir)), []kind{kindAdmitted, kindHandled}; !slices.Equal(got, want) {
			t.Errorf("the log holds %v, want %v", got, want)
		}
	})
}

// A later version's log takes the place of the missing one: no attempt goes on in it.
func TestLaterNewerSchemaRefuses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "log")
		path := filepath.Join(dir, LogFile("orders"))
		l := openTest(t, path, logSettings(Storage{}), false)
		defer l.close()
		g := &Guard{log: l}
		makeFolder(t, dir)
		if err := os.WriteFile(path, []byte(versioned), 0o600); err != nil {
			t.Fatal(err)
		}
		select {
		case <-g.Refused():
			t.Fatal("refused before an attempt read the log")
		default:
		}
		synctest.Sleep(3 * retryEvery)
		var refused *schemaError
		select {
		case <-g.Refused():
		default:
			t.Error("the refusal is not published")
		}
		if err := g.LogError(); !errors.As(err, &refused) || l.currentHealth() != healthFailed {
			t.Errorf("state %d for %v, want a refusal of the schema", l.currentHealth(), err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != versioned {
			t.Errorf("the refused log holds %q (%v)", got, err)
		}
	})
}
