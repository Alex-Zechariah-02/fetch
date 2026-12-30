// A service whose security log turns out to be one that it can never open.

package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Alex-Zechariah-02/fetch/internal/guard"
)

// The first attempt ends with its context before it has read the log, and the next
// one finds the log of a later version.
func TestLaterRefusalEndsTheService(t *testing.T) {
	t.Parallel()
	stack := newProtectedStack(t)
	const later = `{"schema":1,"seq":1,"kind":"request.admitted"}` + "\n"
	path := filepath.Join(stack.dir, guard.LogFile("inventory"))
	if err := os.WriteFile(path, []byte(later), 0o600); err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	s, err := New(ended, Config{Name: "inventory", Keys: stack.secrets.keys("inventory"), Protection: stack.dir})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := Bind(s, "127.0.0.1:0", "127.0.0.1:0", Ingress{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	result := make(chan error, 1)
	go func() { result <- Run(ctx, s, bound, stack.secrets.control) }()
	select {
	case err := <-result:
		if refusal := s.guard.LogError(); refusal == nil || !errors.Is(err, refusal) {
			t.Errorf("Run returned %v, want the refusal %v", err, refusal)
		}
	case <-time.After(20 * time.Second):
		stop()
		t.Fatalf("the service still runs without its log: %v", <-result)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != later {
		t.Errorf("the refused log holds %q (%v)", got, err)
	}
}
