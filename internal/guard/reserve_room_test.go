// A reserve file is made only when the disk keeps its free-space share
// after the file is written.

package guard

import (
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestReserveKeepsFreeSpace(t *testing.T) {
	t.Parallel()
	s := newReserves("orders-security.log", 64<<20, 0)
	const mib = int64(1) << 20
	total := int64(1) << 30
	for _, tc := range []struct {
		free int64
		want bool
	}{
		{129 * mib, false},
		{200 * mib, true},
		{127 * mib, false},
	} {
		if got := s.roomFor(securitylog.Space{Free: tc.free, Total: total}, 63*mib, 0.1); got != tc.want {
			t.Errorf("roomFor with %d of %d free = %t, want %t", tc.free, total, got, tc.want)
		}
	}
	if !s.roomFor(securitylog.Space{Free: mib, Total: 0}, 63*mib, 0.1) {
		t.Error("roomFor with an unknown total = false, want true")
	}
}
