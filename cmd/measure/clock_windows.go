// Windows sample clock: reads QueryPerformanceCounter and its frequency from
// kernel32.dll, so short local requests get a nonzero duration.

package main

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

func newSampleClock() (sampleClock, error) {
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	frequencyProc := kernel.NewProc("QueryPerformanceFrequency")
	counterProc := kernel.NewProc("QueryPerformanceCounter")
	var frequency int64
	ok, _, callErr := frequencyProc.Call(uintptr(unsafe.Pointer(&frequency)))
	if ok == 0 {
		return sampleClock{}, fmt.Errorf("Windows performance-counter frequency is unavailable: %w", callErr)
	}
	if frequency <= 0 {
		return sampleClock{}, errors.New("Windows performance-counter frequency is unavailable")
	}
	read := func() (int64, error) {
		var counter int64
		if ok, _, callErr := counterProc.Call(uintptr(unsafe.Pointer(&counter))); ok == 0 {
			return 0, fmt.Errorf("Windows performance counter is unavailable: %w", callErr)
		}
		return counter, nil
	}
	return sampleClock{name: "QueryPerformanceCounter", frequency: float64(frequency), read: read}, nil
}
