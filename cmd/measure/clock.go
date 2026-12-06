// Sample clock of the latency measurement: a named tick reader and its frequency.
// clock_windows.go and clock_other.go build it for each platform.

package main

// The measurement clock is separate from request timeouts. Windows' Go runtime
// clock reads interrupt time, which can quantize short local requests to zero.
type sampleClock struct {
	name      string
	frequency float64
	read      func() (int64, error)
}
