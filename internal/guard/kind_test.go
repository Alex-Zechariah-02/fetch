// The eviction path may spend the eviction reserve, so only an eviction
// record passes it.

package guard

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestEvictionPathRefusesOtherKinds(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l, err := openLog(t.Context(), filepath.Join(dir, "orders-security.log"), logSettings(Storage{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.commitEviction(t.Context(), &record{Kind: kindAdmitted}, 0); !errors.Is(err, errLogFailed) {
		t.Errorf("an admission on the eviction path gave %v, want errLogFailed", err)
	}
	if err := l.commitEviction(t.Context(), &record{Kind: kindEvicted, File: "orders-security.log.1"}, 0); err != nil {
		t.Errorf("an eviction record gave %v", err)
	}
	l.close()
	if rs := records(t, dir); count(rs, kindAdmitted) != 0 || count(rs, kindEvicted) != 1 {
		t.Errorf("the log holds %+v, want the eviction record only", rs)
	}
}
