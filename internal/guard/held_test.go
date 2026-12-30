// A log that lost its folder or lock while it had work: what it holds, what it answers
// at once, and what its stop counts. The owner of the log stands for the lock here, so
// these tests run on each system; held_unix_test.go moves the folder and the lock.

package guard

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// unrun is an open log with its lock and without a writer, so the test does the
// writer's steps itself.
func unrun(t *testing.T) *securityLog {
	t.Helper()
	cfg := logSettings(Storage{})
	l := newLog(filepath.Join(t.TempDir(), LogFile("orders")), cfg)
	if err := errors.Join(l.own(cfg), l.open()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if l.file != nil {
			if err := l.file.Close(); err != nil {
				t.Error(err)
			}
		}
		if err := l.releaseOwner(); err != nil {
			t.Error(err)
		}
	})
	return l
}

func letGo(t *testing.T, l *securityLog) {
	t.Helper()
	if err := l.owner.Close(); err != nil {
		t.Error(err)
	}
}

func ownAgain(t *testing.T, l *securityLog) {
	t.Helper()
	owner, err := securitylog.Own(l.path)
	if err != nil {
		t.Fatal(err)
	}
	l.owner = owner
}

func lineOf(method string) entry {
	return entry{line: appendRecord(nil, &record{Kind: kindAdmitted, Method: method}), turn: new(turn)}
}

func methodsOf(rs []record) []string {
	var all []string
	for _, r := range rs {
		all = append(all, r.Method)
	}
	return all
}

// The writer uses its slice again for the next batch, and the last attempt of a stop
// can still save both.
func TestHeldBatchIsACopy(t *testing.T) {
	t.Parallel()
	l := unrun(t)
	letGo(t, l)
	batch := []entry{lineOf("PUT")}
	l.answer(batch, l.write(batch))
	batch[0] = lineOf("POST")
	l.answer(batch, l.write(batch))
	ownAgain(t, l)
	if err := l.finish(); err != nil {
		t.Error(err)
	}
	if got, want := methodsOf(fileRecords(t, l.path)), []string{"PUT", "POST"}; !slices.Equal(got, want) {
		t.Errorf("the file holds %v, want %v", got, want)
	}
}

// cutShort is a disk that fills up inside a write, while the log loses its lock.
type cutShort struct {
	*os.File
	lose func()
}

func (f cutShort) WriteAt(data []byte, at int64) (int, error) {
	n, err := f.File.WriteAt(data[:len(data)/2], at)
	f.lose()
	return n, errors.Join(fullDisk(), err)
}

func TestCutRollbackIsRepeated(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]bool{"the cut works later": false, "the cut fails": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := unrun(t)
			if err := l.write([]entry{lineOf("GET")}); err != nil {
				t.Fatal(err)
			}
			first, end := l.path, l.size
			batch := []entry{lineOf("PUT")}
			err := l.saveTo(cutShort{l.file, func() { letGo(t, l) }}, batch[0].line, false)
			if !l.astray(err) {
				t.Fatalf("a write that lost the lock: %v", err)
			}
			l.answer(batch, err)
			if info, err := os.Stat(l.path); err != nil || info.Size() <= end {
				t.Errorf("the file has %d bytes (%v), want the fragment after %d left for its next owner", info.Size(), err, end)
			}
			ownAgain(t, l)
			if broken {
				if err := l.file.Close(); err != nil {
					t.Fatal(err)
				}
			}
			retryNow(l)
			if !l.ready() {
				t.Fatalf("state %d, want a log that writes again", l.currentHealth())
			}
			if broken {
				first = filepath.Join(filepath.Dir(l.path), rotatedName(t, l))
				if got := fileRecords(t, l.path); len(got) != 1 || got[0].Kind != kindRecovered || got[0].File != filepath.Base(first) || got[0].Offset != end {
					t.Errorf("the replacement starts with %+v, want the name and end of the file before it", got)
				}
			} else if info, err := os.Stat(first); err != nil || info.Size() != end {
				t.Errorf("the file has %d bytes (%v) before the next write, want %d", info.Size(), err, end)
			}
			l.resume()
			got := fileRecords(t, l.path)
			if last := got[len(got)-1]; last.Method != http.MethodPut || len(got) != 2 {
				t.Errorf("the log holds %+v, want the held record once, at the end", got)
			}
		})
	}
}

// A rotation had closed the file and not yet renamed it. Its path shows no file while the
// folder is away, which must not end the log's claim on it.
func TestCutRotationKeepsItsFile(t *testing.T) {
	t.Parallel()
	l := unrun(t)
	if err := l.write([]entry{lineOf("GET")}); err != nil {
		t.Fatal(err)
	}
	end := l.size
	if err := l.file.Close(); err != nil {
		t.Fatal(err)
	}
	l.file = nil
	letGo(t, l)
	if err := os.Rename(l.path, l.path+".away"); err != nil {
		t.Fatal(err)
	}
	if err := l.keepActive(errors.New("test: rename failed")); !errors.Is(err, errLogSaved) || l.currentHealth() != healthLost {
		t.Errorf("state %d and %v, want %d and the batch saved", l.currentHealth(), err, healthLost)
	}
	if err := os.Rename(l.path+".away", l.path); err != nil {
		t.Fatal(err)
	}
	ownAgain(t, l)
	retryNow(l)
	if !l.ready() {
		t.Fatalf("state %d, want a log that writes again", l.currentHealth())
	}
	if got := fileRecords(t, l.path); len(got) != 1 || got[0].File != rotatedName(t, l) || got[0].Offset != end {
		t.Errorf("the replacement holds %+v, want one record that names %s at %d", got, rotatedName(t, l), end)
	}
}

func TestLossKeepsTheStateBefore(t *testing.T) {
	t.Parallel()
	look := func(l *securityLog) bool {
		retryNow(l)
		return l.ready()
	}
	for name, tc := range map[string]struct {
		cause  error
		before logHealth
		meet   func(l *securityLog) bool // the writer's step that meets the loss
	}{
		"down":                 {syncError{fullDisk()}, healthDown, look},
		"no space":             {fullDisk(), healthNoSpace, look},
		"full":                 {errFolderFull, healthFull, look},
		"receipt while full":   {errFolderFull, healthFull, func(l *securityLog) bool { return l.writeReceipt(lineOf("")) == nil }},
		"eviction while down":  {syncError{fullDisk()}, healthDown, func(l *securityLog) bool { return l.writeEviction(lineOf("")) == nil }},
		"eviction in no space": {fullDisk(), healthNoSpace, func(l *securityLog) bool { return l.writeEviction(lineOf("")) == nil }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := unrun(t)
			l.recordFailure(tc.cause)
			letGo(t, l)
			if tc.meet(l) {
				t.Error("the step worked without the lock")
			}
			if l.currentHealth() != healthLost || l.before != tc.before {
				t.Errorf("state %d with %d before it, want %d with %d", l.currentHealth(), l.before, healthLost, tc.before)
			}
			if look(l) {
				t.Error("the log writes without the lock")
			}
			ownAgain(t, l)
			if !look(l) {
				t.Errorf("state %d with the lock, want a log that writes", l.currentHealth())
			}
		})
	}
}

// The archiver acts on the answer to its record, so no later write may save it: the file
// stays, and a stop does not wait for the lock.
func TestReceiptIsNeverHeld(t *testing.T) {
	t.Parallel()
	for name, send := range map[string]func(context.Context, *archiver, securitylog.File) error{
		"eviction": func(ctx context.Context, r *archiver, f securitylog.File) error {
			return r.evict(ctx, f, "log_budget", 0)
		},
		"receipt": func(ctx context.Context, r *archiver, f securitylog.File) error {
			return r.log.commitReceipt(ctx, record{Kind: kindArchived, File: f.Name})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r, f, saved := midway(t)
				busy := make(chan struct{})
				wait := func() { <-busy }
				saved.Store(&wait)
				r.log.note(&record{Kind: kindHandled})
				synctest.Wait()
				answered := make(chan error, 1)
				go func() { answered <- send(t.Context(), r, f) }()
				synctest.Wait()
				saved.Store(nil)
				letGo(t, r.log)
				close(busy)
				select {
				case err := <-answered:
					if !errors.Is(err, errIdentity) {
						t.Errorf("the archiver's record without the lock: %v", err)
					}
				case <-time.After(CloseWait):
					t.Error("the archiver has no answer")
				}
				r.log.close()
				var end *stopError
				if err := r.log.result(); !errors.As(err, &end) || !end.ended || end.late || end.unsaved != 0 {
					t.Errorf("the stop: %v, want one in time with no record left", err)
				}
				if _, err := os.Stat(f.Path()); err != nil {
					t.Errorf("the file, which the next owner has now: %v", err)
				}
			})
		})
	}
}

func TestHeldBatchCountsOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := openTest(t, filepath.Join(t.TempDir(), LogFile("orders")), logSettings(Storage{}), true)
		letGo(t, l)
		l.note(&record{Kind: kindHandled})
		synctest.Wait()
		if state := l.currentHealth(); state != healthLost {
			t.Errorf("state %d after a write without the lock, want %d", state, healthLost)
		}
		for range 2 {
			l.note(&record{Kind: kindHandled})
		}
		l.close()
		var end *stopError
		if err := l.result(); !errors.As(err, &end) || !end.ended || end.late || end.unsaved != 3 || !errors.Is(end.cause, errIdentity) {
			t.Errorf("the stop: %v, want 3 records not saved and the lost lock", err)
		}
		if got := fileRecords(t, l.path); len(got) != 0 {
			t.Errorf("the file, which the next owner has now, holds %+v", got)
		}
	})
}
