//go:build !darwin && !linux

package qemu

import (
	"fmt"
	"runtime"
)

// hostProcesses is the process table of a system the driver does not look
// processes up on: run saves no run process, and every lookup is an error, so
// a dead build is never reported as reaped here.
var hostProcesses = processes{
	none:       true,
	started:    func(int) (string, bool, error) { return "", false, errNoProcesses() },
	executable: func(int) (string, error) { return "", errNoProcesses() },
	prefixed:   func(string) ([]process, error) { return nil, errNoProcesses() },
	kill:       func(int) error { return errNoProcesses() },
}

func errNoProcesses() error {
	return fmt.Errorf("the qemu driver looks up processes on macOS and Linux only, "+
		"not on %s", runtime.GOOS)
}
