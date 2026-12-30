// The stop of a guard and its log: each step that can stall is stalled alone. The
// caller gets its answer within the bound, the lock stays with the log until
// nothing can change a file, and nil means that everything was saved in time.

package guard

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

// protected opens a guard as an API does, with one public operation.
func protected(t *testing.T) (*Guard, string) {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	issuer := filepath.Join(dir, "issuer.pem")
	keys, err := json.Marshal([]Key{{Kid: "k1", PublicKeyFile: issuer}})
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string][]byte{
		issuer:                          pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}),
		filepath.Join(dir, KeysFile):    keys,
		filepath.Join(dir, BlockedFile): []byte("[]"),
	} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g, err := New(t.Context(), Config{Dir: dir, API: "orders", Storage: Storage{MinFree: 1, Reserve: 1},
		Operations: []Operation{{ID: "ping", API: "orders", Method: http.MethodGet, Target: "/ping", Count: 100, Window: time.Minute}}})
	if err != nil {
		t.Fatal(err)
	}
	return g, dir
}

// held fails the test unless the log at path still has its owner.
func held(t *testing.T, path string) {
	t.Helper()
	other, err := securitylog.Own(path)
	if !errors.Is(err, securitylog.ErrHeld) {
		t.Errorf("a second open while the stop works = %v, want %v", err, securitylog.ErrHeld)
	}
	if other != nil {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	}
}

// free fails the test unless the log at path can have a new owner.
func free(t *testing.T, path string) {
	t.Helper()
	owner, err := securitylog.Own(path)
	if err != nil {
		t.Errorf("a second open after the stop ended = %v", err)
		return
	}
	if err := owner.Close(); err != nil {
		t.Error(err)
	}
}

// busy sends one request that stays in its handler until release closes; answered
// gets its status.
func busy(t *testing.T, g *Guard) (release chan struct{}, answered chan int) {
	t.Helper()
	entered := make(chan struct{})
	release, answered = make(chan struct{}), make(chan int, 1)
	handler := g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	go func() {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ping", nil))
		answered <- w.Code
	}()
	<-entered
	return release, answered
}

func TestCloseIsBoundedBesideARequestThatStays(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g, dir := protected(t)
		release, answered := busy(t, g)
		started := time.Now()
		first := g.Close()
		if took := time.Since(started); took != 5*time.Second {
			t.Errorf("Close took %v, want 5s", took)
		}
		var left *stopError
		if !errors.As(first, &left) || left.requests != 1 || left.waiting != stepRequests {
			t.Errorf("Close = %v, want the request that has not ended", first)
		}
		if again := g.Close(); again == nil || time.Since(started) != 5*time.Second {
			t.Errorf("a second Close = %v after %v, want the state at once", again, time.Since(started))
		}
		held(t, filepath.Join(dir, LogFile("orders")))
		close(release)
		if status := <-answered; status != http.StatusNoContent {
			t.Errorf("the request that stayed got %d, want 204", status)
		}
		synctest.Wait()
		// Its records are saved although the bound has passed, which stays an error.
		if err := g.Close(); err == nil {
			t.Error("the final result of a stop that missed its bound is nil")
		}
		if n := count(records(t, dir), kindHandled); n != 1 {
			t.Errorf("%d outcomes saved, want 1", n)
		}
		free(t, filepath.Join(dir, LogFile("orders")))
	})
}

func TestStopRefusesNewWorkAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g, dir := protected(t)
		release, answered := busy(t, g)
		closed := make(chan error, 1)
		go func() { closed <- g.Close() }()
		synctest.Wait()
		started := time.Now()
		late := httptest.NewRecorder()
		g.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("a request that came during the stop reached the handler")
		})).ServeHTTP(late, httptest.NewRequest(http.MethodGet, "/ping", nil))
		if late.Code != http.StatusServiceUnavailable || time.Since(started) != 0 {
			t.Errorf("a new request got %d after %v, want 503 at once", late.Code, time.Since(started))
		}
		blocked := httptest.NewRecorder()
		g.Blocked(blocked, httptest.NewRequest(http.MethodPut, "/blocked", strings.NewReader(`["cust-1"]`)))
		if blocked.Code != http.StatusServiceUnavailable || len(*g.blocked.Load()) != 0 {
			t.Errorf("a new blocked list got %d and %d accounts are blocked, want 503 and no change", blocked.Code, len(*g.blocked.Load()))
		}
		close(release)
		if status := <-answered; status != http.StatusNoContent {
			t.Errorf("the request inside got %d, want 204", status)
		}
		if err := <-closed; err != nil {
			t.Errorf("Close = %v, want nil: the request ended in time", err)
		}
		rs := records(t, dir)
		if admitted, handled := count(rs, kindAdmitted), count(rs, kindHandled); admitted != 1 || handled != 1 || len(rs) != 2 {
			t.Errorf("%d admissions, %d outcomes, %d records, want 1, 1 and 2", admitted, handled, len(rs))
		}
	})
}

// Each step that can stall is held alone, once past the bound and once within it.
func TestStopKeepsTheLogWhileAStepStalls(t *testing.T) {
	t.Parallel()
	for name, waiting := range map[string]step{"producer": stepRequests, "sync": stepRecords, "archiver": stepArchiver, "file close": stepFile} {
		for when, hold := range map[string]time.Duration{"past the bound": 2 * CloseWait, "within the bound": CloseWait - time.Second} {
			t.Run(name+" "+when, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					stalled := make(chan struct{})
					cfg := logSettings(Storage{})
					switch waiting {
					case stepRecords:
						cfg.syncFile = afterOpening(func(file *os.File) error {
							<-stalled
							return syncActive(file)
						})
					case stepFile:
						cfg.closeFile = func(file *os.File) error {
							<-stalled
							return file.Close()
						}
					case stepRequests, stepArchiver, stepLock:
					}
					dir := t.TempDir()
					l, err := openLog(t.Context(), filepath.Join(dir, LogFile("orders")), cfg)
					if err != nil {
						t.Fatal(err)
					}
					if waiting == stepArchiver {
						l.archive = newArchiver(l, Storage{Archive: filepath.Join(dir, "archive")})
						l.archive.cancel = func() {}
						go func() {
							<-stalled
							close(l.archive.done)
						}()
					}
					if waiting == stepRequests {
						if !l.producers.enter() {
							t.Fatal("an open log refused a producer")
						}
						go func() {
							<-stalled
							l.note(&record{Kind: kindHandled})
							l.producers.leave()
						}()
					} else {
						l.note(&record{Kind: kindHandled})
					}
					time.AfterFunc(hold, func() { close(stalled) })
					started := time.Now()
					l.close()
					late := hold > CloseWait
					if took := time.Since(started); took != min(hold, CloseWait) {
						t.Errorf("close took %v, want %v", took, min(hold, CloseWait))
					}
					if late {
						var left *stopError
						if !errors.As(l.result(), &left) || left.ended || left.waiting != waiting {
							t.Errorf("the state at the bound is %v, want waiting for %v", l.result(), waiting)
						}
						if left != nil && ((left.requests == 1) != (waiting == stepRequests) || (left.unsaved == 1) != (waiting == stepRecords) || left.archiving != (waiting == stepArchiver)) {
							t.Errorf("the state at the bound is %v, want only the stalled step outstanding", left)
						}
						held(t, l.path)
					}
					<-l.ended
					if err := l.result(); (err != nil) != late {
						t.Errorf("the final result is %v, want an error only past the bound", err)
					}
					if n := count(records(t, dir), kindHandled); n != 1 {
						t.Errorf("%d records saved, want 1", n)
					}
					free(t, l.path)
				})
			})
		}
	}
}

// A file that does not close is a failed step, and the lock is still released.
func TestStopReportsAFailedFileClose(t *testing.T) {
	t.Parallel()
	failed := errors.New("close failed")
	cfg := logSettings(Storage{})
	cfg.closeFile = func(file *os.File) error { return errors.Join(file.Close(), failed) }
	l, err := openLog(t.Context(), filepath.Join(t.TempDir(), LogFile("orders")), cfg)
	if err != nil {
		t.Fatal(err)
	}
	l.close()
	if err := l.result(); !errors.Is(err, failed) {
		t.Errorf("the result is %v, want %v", err, failed)
	}
	free(t, l.path)
}

// The last summary is written without waiting for its minute, and only when it
// counts something.
func TestStopForcesTheLastSummary(t *testing.T) {
	t.Parallel()
	for name, refusals := range map[string]int{"refusals": 3, "none": 0} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, dir := protected(t)
			for range refusals {
				g.refusals.count("ingress", "192.0.2.7")
			}
			if err := g.Close(); err != nil {
				t.Fatal(err)
			}
			var counted uint64
			rs := records(t, dir)
			for _, r := range rs {
				counted += r.Counts["ingress"]
			}
			if want := min(refusals, 1); count(rs, kindSummary) != want || len(rs) != want || counted != uint64(refusals) { // #nosec G115 -- a small count
				t.Errorf("%d summaries of %d refusals among %d records, want %d of %d", count(rs, kindSummary), counted, len(rs), want, refusals)
			}
		})
	}
}
