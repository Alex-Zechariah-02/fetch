// The shared table's FIFO case where named pipes cannot be made: the case
// cannot run here, so the helper fails instead of faking one.

//go:build !unix

package trusted

import "testing"

func makeFIFO(t *testing.T, _ string) {
	t.Helper()
	t.Fatal("a FIFO file needs unix")
}
