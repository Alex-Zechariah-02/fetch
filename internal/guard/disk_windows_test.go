// Windows: a folder's disk identity names its volume, so a folder mounted
// from another volume is not taken for its drive's volume.

package guard

import (
	"strings"
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestDiskOfNamesVolume(t *testing.T) {
	d, err := securitylog.DiskOf(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.ID, `\\?\volume{`) {
		t.Fatalf("disk identity %q is not a volume name", d.ID)
	}
	// The space is read through that name, so the name must be one the space call accepts.
	if d.Total <= 0 || d.Free < 0 || d.Free > d.Total {
		t.Fatalf("space read through %q: free %d of %d", d.ID, d.Free, d.Total)
	}
}
