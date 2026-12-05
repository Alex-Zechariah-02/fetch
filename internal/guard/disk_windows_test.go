// Windows: a folder's disk identity names its volume, so a folder mounted
// from another volume is not taken for its drive's volume.

package guard

import (
	"strings"
	"testing"
)

func TestDiskOfNamesVolume(t *testing.T) {
	d, err := diskOf(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.id, `\\?\volume{`) {
		t.Fatalf("disk identity %q is not a volume name", d.id)
	}
	// The space is read through that name, so the name must be one the space call accepts.
	if d.total <= 0 || d.free < 0 || d.free > d.total {
		t.Fatalf("space read through %q: free %d of %d", d.id, d.free, d.total)
	}
}
