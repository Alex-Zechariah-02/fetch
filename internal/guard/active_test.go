// The active size's rotation marker: a steady read refuses a listing taken
// while the rename runs, and a failed rotation keeps the old count.

package guard

import (
	"errors"
	"testing"
)

func TestSteadyRefusesARotation(t *testing.T) {
	t.Parallel()
	var a activeSize
	a.Store(123)
	var steady bool
	if err := a.rotate(func() error {
		_, steady = a.steady(func() {})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if steady {
		t.Fatal("steady listed during a rotation")
	}
	n, ok := a.steady(func() {})
	if !ok || n != 0 {
		t.Fatalf("steady after a rotation = %d, %t; want 0, true", n, ok)
	}
	a.Store(77)
	failure := errors.New("rename failed")
	if err := a.rotate(func() error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("rotate: %v", err)
	}
	n, ok = a.steady(func() {})
	if !ok || n != 77 {
		t.Fatalf("steady after a failed rotation = %d, %t; want 77, true", n, ok)
	}
	a.Store(5)
	if _, ok := a.steady(func() {
		if err := a.rotate(func() error { return nil }); err != nil {
			t.Error(err)
		}
	}); ok {
		t.Fatal("steady answered across a rotation inside its listing")
	}
}
