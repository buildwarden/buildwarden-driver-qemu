//go:build unix

package qemu

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openNoBlock keeps an open of a chain element that is not a regular file
// (one swapped for a FIFO after its check) from waiting.
const openNoBlock = unix.O_NONBLOCK

// newLink makes the build's link: an unnamed Unix stream socket pair, both
// ends close-on-exec, so that only the QEMU each end is handed to (by
// ExtraFiles) inherits it. Under ForkLock no child started meanwhile takes
// either end before it is marked.
func newLink() (relayEnd, buildEnd *os.File, err error) {
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, fmt.Errorf("making the build link's socket pair: %w", err)
	}
	return os.NewFile(uintptr(fds[0]), "relay link"), os.NewFile(uintptr(fds[1]),
		"build link"), nil
}
