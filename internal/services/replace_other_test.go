// Outside Windows a rename never blocks an open and replaces an open file,
// so neither a key load nor a rotation fails because of the other.

//go:build !windows

package services

func replacing(error) bool {
	return false
}

func refused(error) bool {
	return false
}
