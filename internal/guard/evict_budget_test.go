// Eviction decisions enforce exhausted live capacity without disabling its bound.

package guard

import "testing"

func TestEvictionHonorsRemainingBytes(t *testing.T) {
	t.Parallel()
	files := []logFile{{name: "oldest", dir: "live", bytes: 1}}
	for _, scenario := range []struct {
		remaining int64
		want      int
	}{
		{-1, 0},
		{0, 0},
		{1, -1},
	} {
		if got := oldestOver(files, false, scenario.remaining); got != scenario.want {
			t.Errorf("remaining %d: selected %d, want %d", scenario.remaining, got, scenario.want)
		}
	}
}

func TestArchiveBudgetRetainsItsDisabledMode(t *testing.T) {
	t.Parallel()
	files := []logFile{{name: "oldest", dir: "archive", bytes: 2, archived: true}}
	for _, scenario := range []struct {
		budget int64
		want   int
	}{
		{0, -1},
		{1, 0},
		{2, -1},
	} {
		r := archiver{dir: "archive", budget: scenario.budget}
		if got := r.overArchive(files, 0, 0); got.at != scenario.want {
			t.Errorf("archive budget %d: selected %d, want %d", scenario.budget, got.at, scenario.want)
		}
	}
}
