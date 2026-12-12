//go:build !darwin && !linux && !windows

package duckstore

// physicalMemory is 0 here: the RAM isn't read on this system.
func physicalMemory() uint64 { return 0 }
