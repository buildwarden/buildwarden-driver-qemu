package qemu

import (
	"os"
	"runtime"
	"strings"

	"github.com/buildwarden/buildwarden/driver"
)

// firmwarePaths are where the UEFI firmware a VM with a disk image boots is
// looked for, by QEMU's name of the architecture, the first that exists being
// used: Homebrew's and QEMU's own, then the distributions'. Tests replace it.
var firmwarePaths = map[string][]string{
	"aarch64": {
		"/opt/homebrew/share/qemu/edk2-aarch64-code.fd",
		"/usr/share/qemu/edk2-aarch64-code.fd",
		"/usr/share/AAVMF/AAVMF_CODE.fd", // Debian, Ubuntu: qemu-efi-aarch64
		"/usr/share/OVMF/AAVMF_CODE.fd",
		"/usr/share/edk2/aarch64/QEMU_EFI.fd", // Fedora: edk2-aarch64
	},
	"x86_64": {
		"/opt/homebrew/share/qemu/edk2-x86_64-code.fd",
		"/usr/share/qemu/edk2-x86_64-code.fd",
		"/usr/share/ovmf/OVMF.fd", // Debian, Ubuntu: ovmf
		"/usr/share/OVMF/OVMF_CODE.fd",
		"/usr/share/edk2/ovmf/OVMF_CODE.fd", // Fedora: edk2-ovmf
	},
}

// efiFirmware is the UEFI firmware for arch, or the refusal when this host
// has none: QEMU itself would fail only once the relay VM is up.
func efiFirmware(arch string) (string, error) {
	paths := firmwarePaths[arch]
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", driver.Fixable(firmwareFix(runtime.GOOS, arch),
		"no UEFI firmware for %s found (looked for %s)", arch, strings.Join(paths, ", "))
}

// firmwareArgs give a VM of arch the firmware at path alone, with no store
// for its variables, which it then keeps in memory. On x86-64 it is read-only
// flash, as -bios refuses the firmware QEMU itself ships, whose size it does
// not take.
func firmwareArgs(arch, path string) []string {
	if arch == "x86_64" {
		return []string{"-drive", "if=pflash,format=raw,readonly=on,file=" + path}
	}
	return []string{"-bios", path}
}

// firmwareFix is how the firmware for arch is had on goos.
func firmwareFix(goos, arch string) string {
	switch {
	case goos == "darwin":
		return "install it: brew install qemu"
	case arch == "aarch64":
		return "install it: apt install qemu-efi-aarch64 (or your distro's equivalent)"
	}
	return "install it: apt install ovmf (or your distro's equivalent)"
}
