//go:build !windows

// Sample clock on other platforms: Go's monotonic time in nanoseconds.

package main

import "time"

func newSampleClock() (sampleClock, error) {
	origin := time.Now()
	return sampleClock{name: "Go monotonic", frequency: 1e9, read: func() (int64, error) { return time.Since(origin).Nanoseconds(), nil }}, nil
}
