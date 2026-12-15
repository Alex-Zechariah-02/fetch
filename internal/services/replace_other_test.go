// Outside Windows a rename never blocks an open, so no key load fails
// because of a rotation.

//go:build !windows

package services

func replacing(error) bool {
	return false
}
