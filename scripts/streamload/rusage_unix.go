//go:build darwin || linux

package main

import (
	"runtime"
	"syscall"
	"time"
)

// cpuTime returns the user and system CPU time the process has used, and
// its peak resident set size.
func cpuTime() (time.Duration, uint64) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, 0
	}
	maxRSS := uint64(ru.Maxrss)
	if runtime.GOOS == "linux" {
		// Linux counts it in KiB, macOS in bytes
		maxRSS <<= 10
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano()), maxRSS
}
