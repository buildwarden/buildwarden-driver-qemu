// Package guestfiles holds the files the driver puts into its build VMs:
// warden-io for Linux and for Windows guests, and the direct-boot build VM's
// kernel, initramfs and link-channel stamp, all for the architecture the
// driver is built for. make assets writes them into this directory, untracked,
// and make build embeds them in the driver (build tag guestfiles). Nothing
// else in the driver finds them: no other place is looked in and nothing is
// built at run time.
package guestfiles

import "github.com/buildwarden/buildwarden/driver"

// Files are the guest files of one driver.
type Files struct {
	// LinuxWardenIO and WindowsWardenIO are warden-io, built from the kit pin,
	// for a guest of each system.
	LinuxWardenIO, WindowsWardenIO []byte
	// Kernel and Initramfs are what the direct-boot build VM boots, and Stamp
	// is the initramfs's link-channel stamp (driver.LauncherStamp).
	Kernel, Initramfs, Stamp []byte
}

// What a driver built without its guest files says, in a build's refusal and
// in doctor's.
const (
	Missing    = "this warden-driver-qemu was built without its guest files"
	MissingFix = "build it with 'make build' in buildwarden-driver-qemu, which embeds them"
)

// Get returns the driver's guest files, or a fixable error from a driver
// built without them: it has all five or none.
func Get() (*Files, error) {
	if embedded == nil {
		return nil, driver.Fixable(MissingFix, "%s", Missing)
	}
	return embedded, nil
}
