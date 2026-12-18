// Command warden-driver-qemu is the qemu driver
// (specs/driver-contract/v1.md in buildwarden/buildwarden): warden runs it to
// build in QEMU VMs, Linux or Windows guests, on macOS and Linux hosts.
// warden finds it on PATH or beside itself, and it finds its boot assets and
// guest binaries beside itself.
package main

import (
	"github.com/buildwarden/buildwarden-driver-qemu/internal/qemu"
	"github.com/buildwarden/buildwarden/driver"
	"github.com/buildwarden/buildwarden/driver/drivercmd"
)

func main() {
	// The layer stamp of a prepared image carries the driver's version.
	driver.WardenVersion = qemu.Version
	drivercmd.Main(qemu.Command())
}
