// Eviction decisions enforce exhausted live capacity without disabling its bound.

package guard

import (
	"testing"

	"github.com/Alex-Zechariah-02/apiward/securitylog"
)

func TestEvictionHonorsRemainingBytes(t *testing.T) {
	t.Parallel()
	files := []securitylog.File{{Name: "oldest", Dir: "live", Bytes: 1}}
	for _, scenario := range []struct {
		remaining int64
		want      int
	}{
		{-1, 0},
		{0, 0},
		{1, -1},
	} {
		if got := securitylog.OldestOver(files, false, scenario.remaining); got != scenario.want {
			t.Errorf("remaining %d: selected %d, want %d", scenario.remaining, got, scenario.want)
		}
	}
}

func TestArchiveBudgetRetainsItsDisabledMode(t *testing.T) {
	t.Parallel()
	files := []securitylog.File{{Name: "oldest", Dir: "archive", Bytes: 2, Archived: true}}
	for _, scenario := range []struct {
		budget int64
		want   int
	}{
		{0, -1},
		{1, 0},
		{2, -1},
	} {
		r := archiver{dir: "archive", budget: scenario.budget}
		if got := r.overArchive(files, 0, 0); got.At != scenario.want {
			t.Errorf("archive budget %d: selected %d, want %d", scenario.budget, got.At, scenario.want)
		}
	}
}
