//go:build !darwin && !linux

package main

import "time"

// cpuTime reports nothing where the harness does not read it.
func cpuTime() (time.Duration, uint64) {
	return 0, 0
}
