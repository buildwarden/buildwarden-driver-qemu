package qemu

import "golang.org/x/sys/unix"

// physicalMemoryMiB is this host's memory, in mebibytes.
func physicalMemoryMiB() (int, error) {
	n, err := unix.SysctlUint64("hw.memsize")
	return int(n >> 20), err
}
