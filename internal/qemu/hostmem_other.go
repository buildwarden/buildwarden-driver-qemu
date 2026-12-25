//go:build !darwin && !linux

package qemu

import (
	"fmt"
	"runtime"
)

// physicalMemoryMiB is for the hosts the driver runs builds on, which are
// macOS and Linux (hostRefusal).
func physicalMemoryMiB() (int, error) {
	return 0, fmt.Errorf("the qemu driver does not read it on %s", runtime.GOOS)
}
