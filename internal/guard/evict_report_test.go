// The eviction failure that ends a pass names its file, so the archiver
// prints "security log file <name> not evicted yet: <cause>"; an unreadable
// file's error stays unwrapped, since the pass keeps that file.

package guard

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestEvictionErrorNamesFile(t *testing.T) {
	t.Parallel()
	f := securitylog.File{Name: "a.log.gz"}
	refused := errors.New("record refused")
	var named evictError
	if err := evictionError(f, refused); !errors.As(err, &named) || named.name != "a.log.gz" || !errors.Is(err, refused) {
		t.Errorf("evictionError(%q, refused) = %v, want an evictError naming the file and wrapping the cause", f.Name, err)
	}
	unreadable := fmt.Errorf("%w: not gzip", securitylog.ErrUnreadable)
	if err := evictionError(f, unreadable); errors.As(err, &named) || !errors.Is(err, securitylog.ErrUnreadable) {
		t.Errorf("evictionError(%q, unreadable) = %v, want the unreadable error unwrapped", f.Name, err)
	}
	if err := evictionError(f, nil); err != nil {
		t.Errorf("evictionError(%q, nil) = %v, want nil", f.Name, err)
	}
}
